package host

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/models"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func queued(id, key string) Request {
	return Request{Op: Enqueue, Submit: usecase.Submit{Thread: id, Key: key, Text: key}}
}
func control(id, action, key, text string) Request {
	return Request{Op: ChangeQueue, Thread: id, Change: usecase.QueueChange{Action: action, Key: key, Text: text}}
}
func initial(id string) Request {
	return Request{Op: Send, Submit: usecase.Submit{Key: id, Project: "/project", Text: "start", Provider: "test"}}
}

// Each test provides only the port it expects to be called. None of these
// stubs can start an agent, open storage or even allocate a real workspace.
type workspaceRecorder struct {
	request Request
	failure error
}

func (w *workspaceRecorder) Inspect(_ context.Context, thread, key string, q domain.Inspection) (string, error) {
	w.request = Request{Op: Inspect, Thread: thread, Key: key, Inspection: q}
	return "diff", w.failure
}
func (w *workspaceRecorder) Move(_ context.Context, thread, project string) error {
	w.request = Request{Op: Move, Thread: thread, Project: project}
	return w.failure
}
func (w *workspaceRecorder) Rewind(_ context.Context, thread, key string, opts usecase.Rewind) error {
	w.request = Request{Op: Rewind, Thread: thread, Key: key, Rewind: opts}
	return w.failure
}

func TestRoutesWorkspaceRequests(t *testing.T) {
	for _, req := range []Request{
		{Op: Move, Thread: "one", Project: "/other"},
		{Op: Rewind, Thread: "two", Key: "turn", Rewind: usecase.Rewind{Before: true, Files: true}},
		{Op: Inspect, Thread: "three", Key: "key", Inspection: domain.Inspection{Action: "diff", Source: "turn", Path: "file.go"}},
	} {
		t.Run(string(req.Op), func(t *testing.T) {
			for _, failure := range []error{nil, domain.ErrBusy} {
				w := &workspaceRecorder{failure: failure}
				res, err := New(Services{Workspaces: w}).Call(t.Context(), req, Events{})
				if !reflect.DeepEqual(req, w.request) || !errors.Is(err, failure) {
					t.Fatalf("got %+v, %v", w.request, err)
				}
				if req.Op == Inspect && res.Output != "diff" {
					t.Fatal(res)
				}
			}
		})
	}
}

type comparePort struct {
	Turns
	submitted usecase.Submit
	choices   []string
	failure   error
}

func (p *comparePort) PrepareComparison(_ context.Context, req usecase.Submit, choices []string) (usecase.Comparison, error) {
	p.submitted, p.choices = req, choices
	return usecase.Comparison{Key: "group", Base: "pinned"}, p.failure
}
func (p *comparePort) PrepareTurn(_ context.Context, req usecase.Submit) error {
	p.submitted = req
	return p.failure
}

func TestPrepareStartsNoTurn(t *testing.T) {
	for _, failure := range []error{nil, domain.ErrBusy} {
		port := &comparePort{failure: failure}
		q := Request{Op: Prepare, Submit: usecase.Submit{Thread: "t", Provider: "codex"}}
		r, err := New(Services{Turns: port}).Call(t.Context(), q, Events{})
		if !errors.Is(err, failure) || r.Outcome != nil || !reflect.DeepEqual(port.submitted, q.Submit) {
			t.Fatal(r, err)
		}
	}
}

func TestComparisonPreflightReturnsThePinnedBase(t *testing.T) {
	q := Request{Op: Compare, Submit: usecase.Submit{Key: "group", Project: "/p", Text: "check"}, Choices: []string{"pi", "codex"}}
	for _, failure := range []error{nil, domain.ErrConflict} {
		port := &comparePort{failure: failure}
		res, err := New(Services{Turns: port}).Call(t.Context(), q, Events{})
		if !errors.Is(err, failure) || port.submitted != q.Submit || !slices.Equal(port.choices, q.Choices) || res.Comparison == nil || res.Comparison.Base != "pinned" || res.Comparison.Key != "group" {
			t.Fatal(res, err, port)
		}
	}
}

type autoPort struct {
	Memory
	project string
	enabled bool
}

func (p *autoPort) SetAutomatic(_ context.Context, project string, on bool) error {
	p.project, p.enabled = project, on
	return domain.ErrMemoryChanged
}
func TestAutoMemoryForwardsScopeAndFailure(t *testing.T) {
	p := &autoPort{}
	_, err := New(Services{Memory: p}).Call(t.Context(), Request{Op: AutoMemory, Project: "/p", Enable: true}, Events{})
	if !errors.Is(err, domain.ErrMemoryChanged) || p.project != "/p" || !p.enabled {
		t.Fatal(p, err)
	}
}

type threadPort struct {
	Threads
	idle    bool
	id      string
	failure error
}

func (p *threadPort) Compact(_ context.Context, id string) (int, error) {
	p.id = id
	return 7, p.failure
}
func (p *threadPort) Context(_ context.Context, id string) (usecase.Timeline, error) {
	p.id = id
	active := "turn"
	if p.idle {
		active = ""
	}
	return usecase.Timeline{Thread: domain.Thread{ID: id, Active: active}}, p.failure
}
func TestCompactReturnsServiceCount(t *testing.T) {
	p := &threadPort{}
	res, err := New(Services{Threads: p}).Call(t.Context(), Request{Op: Compact, Thread: "t"}, Events{})
	if err != nil || p.id != "t" || res.Compacted != 7 {
		t.Fatal(res, p, err)
	}
}

type observedPort struct {
	Turns
	effect  domain.Effect
	status  domain.Status
	failure error
}

func (p *observedPort) ObservedTurn(_ context.Context, e domain.Effect) (domain.Turn, error) {
	p.effect = e
	return domain.Turn{Key: e.Key, Status: p.status}, p.failure
}
func TestFollowPropagatesStorageFailureEvenWithAPartialTurn(t *testing.T) {
	failure := errors.New("read failed")
	p := &observedPort{status: domain.Completed, failure: failure}
	r, err := New(Services{Turns: p}).Call(t.Context(), Request{Op: Follow, Thread: "t", Key: "k"}, Events{})
	if !errors.Is(err, failure) || r.Outcome != nil {
		t.Fatal(r, err)
	}
}

func TestFollowReportsOnlyFinishedTurns(t *testing.T) {
	for _, status := range []domain.Status{domain.Running, "invalid", domain.Failed, domain.Interrupted, domain.Completed} {
		p := &observedPort{status: status}
		r, err := New(Services{Turns: p}).Call(t.Context(), Request{Op: Follow, Thread: "t", Key: "k"}, Events{})
		if p.effect != (domain.Effect{Thread: "t", Key: "k"}) {
			t.Fatal(p.effect)
		}
		switch status {
		case "invalid":
			if !errors.Is(err, domain.ErrStale) || r.Outcome != nil {
				t.Fatal(status, r, err)
			}
		case domain.Running:
			if err == nil || errors.Is(err, domain.ErrStale) || r.Outcome != nil {
				t.Fatal(status, r, err)
			}
		default:
			if err != nil || r.Outcome == nil || r.Outcome.Turn.Status != status {
				t.Fatal(status, r, err)
			}
		}
	}
}

func TestContextQueriesOnlyTheActiveTurnAndFollowsItsStream(t *testing.T) {
	threads := &threadPort{idle: true}
	turns := &observedPort{status: domain.Running}
	l := New(Services{Threads: threads, Turns: turns})
	req := Request{Op: Context, Thread: "one"}
	v, err := l.Call(t.Context(), req, Events{})
	if err != nil || v.Pending != nil || v.Timeline == nil || turns.effect != (domain.Effect{}) {
		t.Fatal(v, err, turns.effect)
	}
	threads.idle = false
	e := domain.Effect{Thread: "one", Key: "turn"}
	done := make(chan struct{})
	s := &stream{}
	s.append("progress")
	l.running[e] = runHandle{stream: s, done: done}
	v, err = l.Call(t.Context(), req, Events{})
	if err != nil || v.Pending == nil || v.Pending.Key != e.Key || v.Pending.Status != domain.Running || turns.effect != e {
		t.Fatal(v, err, turns.effect)
	}
	close(done)
	turns.status = domain.Completed
	turns.effect = domain.Effect{}
	var text string
	v, err = l.Call(t.Context(), Request{Op: Follow, Thread: e.Thread, Key: e.Key}, Events{Text: func(v string) { text += v }})
	if err != nil || v.Outcome == nil || v.Outcome.Turn.Status != domain.Completed || turns.effect != e || text != "progress" {
		t.Fatal(v, err, turns.effect, text)
	}
}

func TestContextDoesNotAttachToAnUnownedRunningTurn(t *testing.T) {
	for _, tc := range []struct {
		name            string
		status          domain.Status
		lookup, observe error
		pending         bool
	}{
		{"external", domain.Running, nil, nil, false},
		{"finished_in_gap", domain.Completed, nil, nil, true},
		{"lost_in_gap", "", nil, domain.ErrStale, false},
		{"failed_lookup", "", domain.ErrMissing, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			timeline := &threadPort{failure: tc.lookup}
			observer := &observedPort{status: tc.status, failure: tc.observe}
			res, err := New(Services{Threads: timeline, Turns: observer}).Call(t.Context(), Request{Op: Context, Thread: "one"}, Events{})
			want := domain.Effect{Thread: "one", Key: "turn"}
			failure := tc.observe
			if tc.lookup != nil {
				want = domain.Effect{}
				failure = tc.lookup
			}
			if !errors.Is(err, failure) || observer.effect != want || timeline.id != "one" || (res.Pending != nil) != tc.pending {
				t.Fatal(res, err, observer.effect)
			}
			if res.Pending != nil && (res.Pending.Key != "turn" || res.Pending.Status != tc.status) {
				t.Fatal(res.Pending)
			}
		})
	}
}

type modelQuery struct {
	got  Request
	fail error
}

func (p *modelQuery) Models(_ context.Context, project, provider string, refresh bool) (models.Catalog, error) {
	p.got = Request{Op: Models, Project: project, Provider: provider, Refresh: refresh}
	return models.Build(provider, models.Snapshot{}, nil), p.fail
}

func (p *modelQuery) CheckModels(ctx context.Context, project, provider string, requested bool) (models.Catalog, error) {
	v, err := p.Models(ctx, project, provider, requested)
	p.got.Op = CheckModels
	return v, err
}

func TestModelQueriesUseOnlyTheProfilePort(t *testing.T) {
	for _, op := range []Op{Models, CheckModels} {
		for _, refresh := range []bool{false, true} {
			for _, failure := range []error{nil, domain.ErrSettings} {
				p := &modelQuery{fail: failure}
				want := Request{Op: op, Project: "/project", Provider: "pi", Refresh: refresh}
				v, err := New(Services{ModelQueries: p}).Call(t.Context(), want, Events{})
				if !reflect.DeepEqual(p.got, want) || !errors.Is(err, failure) || (failure == nil) != (v.Models != nil) {
					t.Fatal(p, v, err)
				}
				if v.Models != nil && (v.Models.Provider != "pi" || v.Models.Source != "bundled") {
					t.Fatal(v.Models)
				}
				if v.Models != nil && (op == Models) != (len(v.Models.Options) > 0) {
					t.Fatal("unexpected model payload", op, v.Models)
				}
			}
		}
	}
}

func TestDetachedRequestNeverStartsALocalTurn(t *testing.T) {
	if _, err := New(Services{}).Call(t.Context(), Request{Op: Send, Submit: initial("a").Submit, Detach: true}, Events{}); err == nil {
		t.Fatal("launched without a server")
	}
}

func TestBindPortsToOneApplication(t *testing.T) {
	app := &usecase.Service{}
	s := Bind(app)
	if s.Turns != app || s.Threads != app || s.Queues != app || s.ModelQueries != app || s.UsageQueries != app || s.Workspaces != app || s.Memory != app {
		t.Fatal("inconsistent service wiring")
	}
}

func TestUnknownSteeringOutcomeClosesOnlyABrokenChannel(t *testing.T) {
	for _, tc := range []struct {
		name     string
		delivery agent.Delivery
		err      error
		open     bool
	}{
		{"disconnected", agent.Unknown, context.Canceled, false}, {"unknown", agent.Unknown, nil, true}, {"rejected", agent.Rejected, context.Canceled, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := New(Services{})
			effect := domain.Effect{Thread: "t", Key: "running"}
			l.running[effect] = runHandle{steer: func(_ context.Context, key, text string) (agent.Delivery, error) {
				if key != "steer" || text != "wait" {
					t.Fatal(key, text)
				}
				return tc.delivery, tc.err
			}}
			res, err := l.Call(t.Context(), Request{Op: Steer, Key: "running", Submit: usecase.Submit{Thread: "t", Key: "steer", Text: "wait"}}, Events{})
			expected := SteerResult{Thread: "t", Run: "running", Key: "steer", Delivery: tc.delivery}
			if !errors.Is(err, tc.err) || res.Steered == nil || *res.Steered != expected || res.Steered.Rejected() != (tc.name == "rejected") || (l.sender(effect, false) != nil) != tc.open {
				t.Fatal(res.Steered, err)
			}
		})
	}
}
