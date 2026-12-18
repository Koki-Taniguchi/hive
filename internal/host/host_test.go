//go:build !hiveunit

package host

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/teststore"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

type localDriver func(context.Context, agent.Request, agent.Hooks) (agent.Result, error)

func (d localDriver) Resolve(provider, model string) (agent.Connection, error) {
	return agent.Connection{Target: policy.Target{Provider: provider, Model: model}, Driver: d}, nil
}
func (d localDriver) Run(ctx context.Context, in agent.Request, h agent.Hooks) (agent.Result, error) {
	return d(ctx, in, h)
}

func testLocal(t *testing.T, driver localDriver) *Local {
	t.Helper()
	db := teststore.New(t).Open(t)
	return New(Bind(&usecase.Service{Tx: db, Locks: db, Threads: db, Conversation: db, Receipts: db, Outbox: db, Queues: db, Sessions: db, Memories: db, Quotas: db, Agents: driver, Now: time.Now}))
}
func TestLocalOperations(t *testing.T) {
	ctx := t.Context()
	var starts int
	l := testLocal(t, func(c context.Context, q agent.Request, h agent.Hooks) (agent.Result, error) {
		if !h.Ask(q.Key, "read", "details") {
			t.Error("confirmation not forwarded")
		}
		h.Write("answer")
		return agent.Result{Text: "answer"}, nil
	})
	request := Request{Op: Send, Submit: usecase.Submit{Key: "once", Provider: "one", Project: "/project", Text: "q"}}
	for _, q := range []Request{{Op: "invalid"}, {Op: Send, Detach: true}, {Op: Send}, {Op: Stop, Thread: "t", Key: "cancel"}} {
		if _, err := l.Call(ctx, q, Events{}); err == nil {
			t.Fatal(q)
		}
	}
	var text string
	h := Events{
		Started: func(id, key string) {
			if id != key || key != "once" {
				t.Fatal(id, key)
			}
			starts++
		},
		Text: func(s string) { text += s },
		Confirm: func(c context.Context, a agent.Approval) agent.Decision {
			return agent.Decision{Allow: starts == 1 && c.Err() == nil && a.Run == "once" && a.Action == "read"}
		},
	}
	for _, retry := range []bool{false, true} {
		r, err := l.Call(ctx, request, h)
		if err != nil || r.Outcome.Replayed != retry || r.Outcome.Turn.Status != domain.Completed || starts != 1 || text != "answer" {
			t.Fatal(r, err, starts, text)
		}
	}
	call := func(q Request) Response {
		t.Helper()
		r, err := l.Call(ctx, q, Events{})
		if err != nil {
			t.Fatal(q, err)
		}
		return r
	}
	if got := call(Request{Op: List}).Threads; len(got) != 1 || got[0].Active != "" {
		t.Fatal(got)
	}
	if u := call(Request{Op: Usage, Thread: "once"}).Usage; len(u) != 1 || u[0].Key != "once" {
		t.Fatal(u)
	}
	call(Request{Op: Configure, Thread: "once", Provider: "next", Model: "v2"})
	call(Request{Op: Clear, Thread: "once"})
	v := call(Request{Op: Show, Thread: "once"}).Timeline
	if v.Thread.Target.Model != "v2" || v.Thread.Target.Provider != "next" || v.Thread.Head != 0 || v.Thread.Epoch != 2 || len(v.Turns) != 1 {
		t.Fatal(v)
	}
	note := "x"
	call(Request{Op: EditNote, Project: "/project", Name: "n", Value: &note})
	if m := call(Request{Op: Notes, Project: "/project"}).Memory; m.Notes["n"] != note {
		t.Fatal(m)
	}
	call(Request{Op: EditNote, Project: "/project", Name: "n"})
	if len(l.running) != 0 {
		t.Fatal("leaked cancellation handle")
	}
}

func TestStopRequiresCurrentKey(t *testing.T) {
	synctest.Test(t, stopRequiresCurrentKey)
}

func stopRequiresCurrentKey(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	running := make(chan struct{})
	l := testLocal(t, func(run context.Context, q agent.Request, h agent.Hooks) (agent.Result, error) {
		close(running)
		<-run.Done()
		return agent.Result{}, run.Err()
	})
	result := make(chan error, 1)
	go func() {
		r, err := l.Call(ctx, Request{Op: Send, Submit: usecase.Submit{Key: "active", Text: "hi", Project: "/dir"}}, Events{})
		if err == nil && r.Outcome.Turn.Status != domain.Interrupted {
			err = errors.New("stop not recorded")
		}
		result <- err
	}()
	select {
	case <-running:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	q := Request{Op: Stop, Thread: "active", Key: "stale"}
	if _, err := l.Call(ctx, q, Events{}); !errors.Is(err, domain.ErrStale) {
		t.Fatal(err)
	}
	q.Key = "active"
	if _, err := l.Call(ctx, q, Events{}); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	if _, err := l.Call(ctx, q, Events{}); !errors.Is(err, domain.ErrStale) {
		t.Fatal(err)
	}
}
func TestUsageReportUsesJournalOnly(t *testing.T) {
	l := testLocal(t, func(context.Context, agent.Request, agent.Hooks) (agent.Result, error) {
		t.Fatal("started model")
		return agent.Result{}, nil
	})
	r, err := l.Call(t.Context(), Request{Op: Usage, Period: "24h"}, Events{})
	if err != nil || r.Report == nil || r.Report.Period != "24h" || len(r.Report.Rows) != 0 {
		t.Fatal(r, err)
	}
}
func TestLimitRequestCannotStartTurn(t *testing.T) {
	l := testLocal(t, func(context.Context, agent.Request, agent.Hooks) (agent.Result, error) {
		t.Fatal("turn started")
		return agent.Result{}, nil
	})
	q := Request{Op: Usage, Refresh: true, Provider: "pi"}
	r, err := l.Call(t.Context(), q, Events{})
	if err != nil || len(r.Usage) != 1 || r.Usage[0].Check != "unsupported" {
		t.Fatal(r, err)
	}
	for _, bad := range []Request{{Op: Usage, Refresh: true, Thread: "x"}, {Op: Usage, Provider: "x", Model: "m"}, {Op: Usage, Period: "7d", Refresh: true}} {
		if _, err = l.Call(t.Context(), bad, Events{}); err == nil {
			t.Fatal(bad)
		}
	}
}
