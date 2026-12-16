package host

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"hive/internal/agent"
	"hive/internal/domain"
	"hive/internal/infra/journal"
	"hive/internal/policy"
	"hive/internal/usecase"
)

type localDriver func(context.Context, agent.Request, agent.Hooks) (agent.Result, error)

func (d localDriver) Resolve(provider, model string) (agent.Connection, error) {
	return agent.Connection{Target: policy.Target{Provider: provider, Model: model}, Driver: d}, nil
}
func (d localDriver) Run(ctx context.Context, in agent.Request, h agent.Hooks) (agent.Result, error) {
	return d(ctx, in, h)
}

func testLocal(t *testing.T, driver localDriver) *Local {
	db, err := journal.Open(filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return New(&usecase.Service{Tx: db, Locks: db, Threads: db, Conversation: db, Receipts: db, Outbox: db, Sessions: db, Memories: db, Agents: driver, Now: time.Now})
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
		Confirm: func(c context.Context, a agent.Approval) bool {
			return starts == 1 && c.Err() == nil && a.Run == "once" && a.Action == "read"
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
