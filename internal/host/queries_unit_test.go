package host

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/catalog"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/meter"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// Record calls at the application boundary. Requests are reconstructed
// from port arguments so a lost or swapped field is observable.
type routeRecorder struct {
	Services
	calls   []Request
	failure error
	owner   string
}

func (p *routeRecorder) record(q Request) error {
	p.calls = append(p.calls, q)
	return p.failure
}

func (p *routeRecorder) Find(_ context.Context, q catalog.Query) ([]domain.Thread, error) {
	return []domain.Thread{{ID: "found"}}, p.record(Request{Op: List, Query: q})
}
func (p *routeRecorder) Show(_ context.Context, id string) (usecase.Timeline, error) {
	return usecase.Timeline{Thread: domain.Thread{ID: id}}, p.record(Request{Op: Show, Thread: id})
}
func (p *routeRecorder) Organize(_ context.Context, id string, c usecase.ThreadChange) error {
	return p.record(Request{Op: Organize, Thread: id, Edit: c})
}
func (p *routeRecorder) ClearFor(_ context.Context, id, run string) error {
	return p.record(Request{Op: Clear, Thread: id, Key: run})
}
func (p *routeRecorder) SetGoal(_ context.Context, thread, text string, expected uint64) error {
	return p.record(Request{Op: SetGoal, Thread: thread, Value: &text, Expected: &expected})
}
func (p *routeRecorder) ResolveGoal(_ context.Context, thread string, accept bool, expected uint64) error {
	return p.record(Request{Op: ResolveGoal, Thread: thread, Accept: &accept, Expected: &expected})
}
func (p *routeRecorder) Configure(_ context.Context, id, provider, model string) error {
	return p.record(Request{Op: Configure, Thread: id, Provider: provider, Model: model})
}
func (p *routeRecorder) Queue(_ context.Context, id, owner string) (usecase.QueueView, error) {
	p.owner = owner
	return usecase.QueueView{Thread: id, Paused: true}, p.record(Request{Op: Queue, Thread: id})
}

func TestThreadAndQueueRouting(t *testing.T) {
	for _, tc := range []struct {
		q    Request
		want Response
	}{
		{Request{Op: List, Query: catalog.Query{Project: "/one", Text: "topic", Exact: true}}, Response{Threads: []domain.Thread{{ID: "found"}}}},
		{Request{Op: Show, Thread: "two"}, Response{Timeline: &usecase.Timeline{Thread: domain.Thread{ID: "two"}}}},
		{Request{Op: Organize, Thread: "three", Edit: usecase.ThreadChange{Action: "rename", Value: "other"}}, Response{}},
		{Request{Op: Clear, Thread: "four"}, Response{}},
		{Request{Op: Clear, Thread: "four", Key: "run"}, Response{}},
		{Request{Op: SetGoal, Thread: "four", Value: new("check alignment"), Expected: new(uint64(5))}, Response{}},
		{Request{Op: ResolveGoal, Thread: "four", Accept: new(true), Expected: new(uint64(6))}, Response{}},
		{Request{Op: ResolveGoal, Thread: "four", Accept: new(false), Expected: new(uint64(7))}, Response{}},
		{Request{Op: Configure, Thread: "five", Provider: "codex", Model: "fast"}, Response{}},
		{Request{Op: Queue, Thread: "six"}, Response{Queue: &usecase.QueueView{Thread: "six", Paused: true}}},
	} {
		t.Run(string(tc.q.Op), func(t *testing.T) {
			for _, failure := range []error{nil, domain.ErrMissing} {
				p := &routeRecorder{failure: failure}
				l := New(Services{Threads: p, Queues: p})
				l.server = "owner"
				got, err := l.Call(t.Context(), tc.q, Events{})
				if !reflect.DeepEqual(p.calls, []Request{tc.q}) || !errors.Is(err, failure) || err == nil && !reflect.DeepEqual(got, tc.want) {
					t.Fatal(p.calls, got, err)
				}
				if (tc.q.Op == Queue) != (p.owner == "owner") {
					t.Fatal(p.owner)
				}
			}
		})
	}
}

func (p *routeRecorder) ReadNotes(_ context.Context, project, name, match string) (domain.Memory, error) {
	return domain.Memory{Project: project, Revision: 5}, p.record(Request{Op: Notes, Project: project, Name: name, Match: match})
}
func (p *routeRecorder) ChangeNote(_ context.Context, project, name string, value *string, revision *uint64, undo bool) error {
	return p.record(Request{Op: EditNote, Project: project, Name: name, Value: value, Expected: revision, Undo: undo})
}
func TestMemoryRoutingPreservesScopeAndRevision(t *testing.T) {
	value, revision := "rule", uint64(4)
	for _, q := range []Request{
		{Op: Notes, Project: "/x", Name: "build", Match: "go"},
		{Op: EditNote, Project: "/y", Name: "format", Value: &value, Expected: &revision},
		{Op: EditNote, Project: domain.GlobalMemory, Expected: &revision, Undo: true},
	} {
		for _, failure := range []error{nil, domain.ErrMemoryChanged} {
			p := &routeRecorder{failure: failure}
			r, err := New(Services{Memory: p}).Call(t.Context(), q, Events{})
			if !errors.Is(err, failure) || !reflect.DeepEqual(p.calls, []Request{q}) {
				t.Fatal(p.calls, err)
			}
			var want Response
			if q.Op == Notes {
				want.Memory = &domain.Memory{Project: q.Project, Revision: 5}
			}
			if err == nil && !reflect.DeepEqual(r, want) {
				t.Fatal(r)
			}
		}
	}
}

func (p *routeRecorder) CheckUsage(_ context.Context, provider string, refresh bool) ([]usecase.Observation, error) {
	return []usecase.Observation{{Check: "account"}}, p.record(Request{Op: Usage, Provider: provider, Refresh: refresh})
}
func (p *routeRecorder) Usage(_ context.Context, id string) ([]usecase.Observation, error) {
	return []usecase.Observation{{Thread: id}}, p.record(Request{Op: Usage, Thread: id})
}
func (p *routeRecorder) Report(_ context.Context, id, period, model, group string) (meter.Report, error) {
	return meter.Report{Period: period, GroupBy: group}, p.record(Request{Op: Usage, Thread: id, Period: period, Model: model, GroupBy: group})
}

func TestUsageRoutingKeepsAccountAndHistorySeparate(t *testing.T) {
	for _, tc := range []struct {
		name string
		q    Request
		want Response
	}{
		{"all", Request{Op: Usage, Refresh: true}, Response{Usage: []usecase.Observation{{Check: "account"}}}},
		{"current profiles", Request{Op: Usage, CurrentProfiles: true}, Response{Usage: []usecase.Observation{{Check: "account"}}}},
		{"cached", Request{Op: Usage, Provider: "codex"}, Response{Usage: []usecase.Observation{{Check: "account"}}}},
		{"refresh", Request{Op: Usage, Provider: "pi", Refresh: true}, Response{Usage: []usecase.Observation{{Check: "account"}}}},
		{"thread", Request{Op: Usage, Thread: "t"}, Response{Usage: []usecase.Observation{{Thread: "t"}}}},
		{"period", Request{Op: Usage, Thread: "t", Period: "7d", Model: "fast"}, Response{Report: &meter.Report{Period: "7d"}}},
		{"grouped", Request{Op: Usage, Thread: "t", Period: "all", GroupBy: "project"}, Response{Report: &meter.Report{Period: "all", GroupBy: "project"}}},
		{"no period", Request{Op: Usage, GroupBy: "session"}, Response{Report: &meter.Report{GroupBy: "session"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, failure := range []error{nil, domain.ErrBusy} {
				p := &routeRecorder{failure: failure}
				sent := tc.q
				sent.CurrentProfiles = false // selects the account usage, but is not passed on
				r, err := New(Services{UsageQueries: p}).Call(t.Context(), tc.q, Events{})
				if !errors.Is(err, failure) || !reflect.DeepEqual(p.calls, []Request{sent}) || err == nil && !reflect.DeepEqual(r, tc.want) {
					t.Fatal(p.calls, r, err)
				}
			}
		})
	}
}
func TestInvalidOperationsDoNotReachServices(t *testing.T) {
	for _, q := range []Request{
		{Op: "unsupported"},
		{Op: SetGoal, Thread: "four", Value: new("")},
		{Op: SetGoal, Thread: "four", Expected: new(uint64(5))},
		{Op: ResolveGoal, Thread: "four", Accept: new(false)},
		{Op: ResolveGoal, Thread: "four", Expected: new(uint64(5))},
		{Op: Usage, Provider: "codex", Thread: "id"},
		{Op: Usage, Refresh: true, Period: "7d"},
		{Op: Usage, Refresh: true, Model: "x"},
		{Op: Usage, Provider: "codex", GroupBy: "project"},
	} {
		if v, e := New(Services{}).Call(t.Context(), q, Events{}); e == nil || !reflect.DeepEqual(v, Response{}) {
			t.Fatal(q, e, v)
		}
	}
}

type compactor struct {
	Threads
	calls []string
}

func (c *compactor) Compact(_ context.Context, thread string) (int, error) {
	c.calls = append(c.calls, "compact "+thread)
	return 1, nil
}

type summarizingCompactor struct{ compactor }

func (c *summarizingCompactor) CompactWithSummary(_ context.Context, thread, through, summary string) (int, error) {
	c.calls = append(c.calls, "summarize "+thread+" "+through+" "+summary)
	return 2, nil
}

func TestCompactRecordsASummaryOnlyWhenBothSidesHaveOne(t *testing.T) {
	plain, full := &compactor{}, &summarizingCompactor{}
	for _, tc := range []struct {
		port    Threads
		calls   *[]string
		summary string
		want    string
		turns   int
	}{
		{full, &full.calls, "short", "summarize t run short", 2},
		{full, &full.calls, "", "compact t", 1},
		{plain, &plain.calls, "short", "compact t", 1},
	} {
		*tc.calls = nil
		r, err := New(Services{Threads: tc.port}).Call(t.Context(), Request{Op: Compact, Thread: "t", Key: "run", Summary: tc.summary}, Events{})
		if err != nil || r.Compacted != tc.turns || len(*tc.calls) != 1 || (*tc.calls)[0] != tc.want {
			t.Errorf("%q: %v %+v %v", tc.want, *tc.calls, r, err)
		}
	}
}
