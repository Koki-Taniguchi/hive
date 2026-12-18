package usecase_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/repository"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/history"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/teststore"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

type registryFunc func(string, string) (agent.Connection, error)

func (r registryFunc) Resolve(p, m string) (agent.Connection, error) { return r(p, m) }

type runFunc func(context.Context, agent.Request, agent.Hooks) (agent.Result, error)

func (f runFunc) Run(ctx context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
	return f(ctx, r, h)
}
func (f runFunc) Resolve(p, m string) (agent.Connection, error) {
	if p == "" || p == "missing" {
		return agent.Connection{}, errors.New("unknown agent")
	}
	return agent.Connection{Target: policy.Target{Provider: p, Model: m, Profile: "profile"}, Resumable: true, Driver: f}, nil
}

const testHome = "/home/tester/.hive"

func newStore(t *testing.T) *teststore.Fixture { t.Helper(); return teststore.New(t) }

func open(t *testing.T, fixture *teststore.Fixture, run runFunc) *usecase.Service {
	t.Helper()
	d := fixture.Open(t)
	return &usecase.Service{Tx: d, Locks: d, Threads: d, Conversation: d, Sessions: d, Receipts: d, Outbox: d, Queues: d, Memories: d, Quotas: d, Agents: run, Now: func() time.Time { return time.Unix(7, 0) }}
}
func idleService(t *testing.T) *usecase.Service {
	t.Helper()
	s := open(t, newStore(t), nil)
	saveThread(t, s, domain.Thread{ID: "root", Project: "/project", Target: policy.Target{Provider: "codex"}, Epoch: 1})
	return s
}

func follow(key string) usecase.Submit {
	return usecase.Submit{Key: key, Thread: "root", Text: "prompt-" + key}
}

func first(key string) usecase.Submit {
	return usecase.Submit{Key: key, Project: "/project", Provider: "a", Text: "alpha"}
}
func send(t *testing.T, s *usecase.Service, c usecase.Submit) usecase.Outcome {
	t.Helper()
	o, err := s.Send(t.Context(), c, agent.Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	return o
}
func TestSwitchReturnAndClear(t *testing.T) {
	var requests []agent.Request
	fixture := newStore(t)
	run := func(ctx context.Context, req agent.Request, _ agent.Hooks) (agent.Result, error) {
		requests = append(requests, req)
		return agent.Result{Text: "reply-" + req.Key, Session: "native-" + req.Key}, nil
	}
	s := open(t, fixture, run)
	a := first("begin")
	if o := send(t, s, a); o.Turn.Route != policy.Fresh || o.Turn.Status != domain.Completed {
		t.Fatal(o)
	}
	s = open(t, fixture, run)
	next := func(id, p string) usecase.Submit {
		return usecase.Submit{Thread: "begin", Key: id, Text: id, Provider: p}
	}
	if o := send(t, s, next("more", "")); o.Turn.Route != policy.Resume || requests[1].ResumeID != "native-begin" || requests[1].Context != "" {
		t.Fatal(o, requests)
	}
	b := send(t, s, next("other", "b"))
	if b.Turn.Route != policy.Handoff || !strings.Contains(requests[2].Context, "reply-more") {
		t.Fatal(b, requests[2])
	}
	back := send(t, s, next("return", "a"))
	if back.Turn.Route != policy.Handoff || requests[3].ResumeID != "" || !strings.Contains(requests[3].Context, "reply-other") {
		t.Fatal(back, requests[3])
	}
	if o := send(t, s, a); !o.Replayed || o.Turn.Reply.Text != "reply-begin" || len(requests) != 4 {
		t.Fatal(o)
	}
	a.Text = "changed"
	if _, err := s.Send(t.Context(), a, agent.Hooks{}); !errors.Is(err, domain.ErrConflict) {
		t.Fatal(err)
	}
	if err := s.Clear(t.Context(), "begin"); err != nil {
		t.Fatal(err)
	}
	if o := send(t, s, next("reset", "a")); o.Turn.Route != policy.Fresh || requests[4].Context != "" || requests[4].ResumeID != "" {
		t.Fatal(o)
	}
	send(t, s, next("switch", "b"))
	if strings.Contains(requests[5].Context, "alpha") || !strings.Contains(requests[5].Context, "reset") {
		t.Fatal(requests[5])
	}
	view, err := s.Show(t.Context(), "begin")
	if err != nil || len(view.Turns) != 6 || view.Thread.Head != 2 || view.Thread.Epoch != 2 {
		t.Fatal(view, err)
	}
}

func TestBudgetFailureDoesNotReserveRequest(t *testing.T) {
	calls := 0
	s := open(t, newStore(t), func(_ context.Context, r agent.Request, _ agent.Hooks) (agent.Result, error) {
		calls++
		if len(r.Context) != 1025 {
			t.Fatal(len(r.Context))
		}
		return agent.Result{Text: "ok"}, nil
	})
	c := first("budget")
	c.IncludeMemory = true
	c.HistoryBudget = 1024
	v := strings.Repeat("a", 1025-len("{\"project_notes\":{\"m\":\"\"}}"))
	if err := s.EditNote(t.Context(), c.Project, "m", &v); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Send(t.Context(), c, agent.Hooks{Started: func(string, string) { t.Fatal("started before validation") }}); !errors.Is(err, history.ErrBudget) {
		t.Fatal(err)
	}
	if list, err := s.List(t.Context()); err != nil || len(list) != 0 || calls != 0 {
		t.Fatal(list, calls, err)
	}
	c.HistoryBudget++
	if got := send(t, s, c); got.Replayed || got.Turn.Status != domain.Completed || calls != 1 {
		t.Fatal(got, calls)
	}
}

func TestTwoClientsWhileProviderIsBlocked(t *testing.T) {
	// If a regression stops the driver from starting, advance the deadline
	// without making each mutant wait five wall-clock seconds.
	synctest.Test(t, twoClientsWhileProviderIsBlocked)
}

func twoClientsWhileProviderIsBlocked(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	started := make(chan string, 2)
	unblock := make(chan struct{})
	var called atomic.Int32
	run := func(ctx context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
		called.Add(1)
		started <- r.Key
		select {
		case <-unblock:
			return agent.Result{Text: "done"}, nil
		case <-ctx.Done():
			return agent.Result{}, ctx.Err()
		}
	}
	fixture := newStore(t)
	a, b := open(t, fixture, run), open(t, fixture, run)
	var group sync.WaitGroup
	for i, s := range []*usecase.Service{a, b} {
		key := fmt.Sprint(i)
		group.Go(func() {
			o, err := s.Send(ctx, first(key), agent.Hooks{})
			if err != nil || o.Turn.Status != domain.Completed {
				t.Error(err, o)
			}
		})
		select {
		case got := <-started:
			if got != key {
				t.Fatal(got)
			}
		case <-ctx.Done():
			t.Fatal("a different thread blocked on provider execution")
		}
	}
	if err := b.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	o, err := b.Send(ctx, first("0"), agent.Hooks{})
	if err != nil || !o.Replayed || o.Turn.Status != domain.Running {
		t.Fatal(o, err)
	}
	if _, err := b.Send(ctx, usecase.Submit{Thread: "0", Key: "next", Text: "new"}, agent.Hooks{}); !errors.Is(err, domain.ErrBusy) {
		t.Fatal(err)
	}
	if err := b.Clear(ctx, "0"); !errors.Is(err, domain.ErrBusy) {
		t.Fatal(err)
	}
	items, err := b.List(ctx)
	if err != nil || len(items) != 2 {
		t.Fatal(items, err)
	}
	if called.Load() != 2 {
		t.Fatal(called.Load())
	}
	close(unblock)
	group.Wait()
}

type brokenOutbox struct{ repository.Outbox }

var errStorage = errors.New("injected storage error")

func (b brokenOutbox) Reserve(context.Context, tx.WritableTx, domain.Effect) error { return errStorage }
func TestFailBeforeDispatch(t *testing.T) {
	s := open(t, newStore(t), func(context.Context, agent.Request, agent.Hooks) (agent.Result, error) {
		t.Fatal("called on rollback")
		return agent.Result{}, nil
	})
	s.Outbox = brokenOutbox{s.Outbox}
	if _, err := s.Send(t.Context(), first("r"), agent.Hooks{}); !errors.Is(err, errStorage) {
		t.Fatal(err)
	}
	if _, err := s.Show(t.Context(), "r"); !errors.Is(err, domain.ErrMissing) {
		t.Fatal(err)
	}
}

type brokenSessions struct{ repository.Sessions }

func (b brokenSessions) SaveSession(context.Context, tx.WritableTx, policy.Session) error {
	return errStorage
}
func TestFailAfterDispatchRecoveryNeverRepeats(t *testing.T) {
	fixture := newStore(t)
	calls := 0
	run := func(context.Context, agent.Request, agent.Hooks) (agent.Result, error) {
		calls++
		return agent.Result{Session: "s"}, nil
	}
	s := open(t, fixture, run)
	s.Sessions = brokenSessions{s.Sessions}
	if _, err := s.Send(t.Context(), first("r"), agent.Hooks{}); !errors.Is(err, errStorage) {
		t.Fatal(err)
	}
	s = open(t, fixture, run)
	if err := s.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := s.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	o := send(t, s, first("r"))
	if !o.Replayed || o.Turn.Status != domain.Interrupted || o.Turn.Reply.Session != "" || calls != 1 {
		t.Fatal(o, calls)
	}
	x := send(t, s, usecase.Submit{Thread: "r", Text: "again", Key: "next"})
	if x.Turn.Route != policy.Handoff || x.Turn.Status != domain.Completed || calls != 2 {
		t.Fatal(x, calls)
	}
}

func TestMemoryIsProjectScopedAndOptIn(t *testing.T) {
	var last agent.Request
	s := open(t, newStore(t), func(_ context.Context, r agent.Request, _ agent.Hooks) (agent.Result, error) {
		last = r
		return agent.Result{Session: "s"}, nil
	})
	ctx := t.Context()
	msg := "value1"
	other := "do-not-share"
	for dir, v := range map[string]string{"/project": msg, "/other": other} {
		if err := s.EditNote(ctx, dir, "one", &v); err != nil {
			t.Fatal(err)
		}
	}
	send(t, s, first("r"))
	if last.Context != "" {
		t.Fatal(last)
	}
	c := usecase.Submit{Thread: "r", Text: "with", Key: "follow", IncludeMemory: true}
	send(t, s, c)
	if last.ResumeID != "" || !strings.Contains(last.Context, msg) || strings.Contains(last.Context, other) {
		t.Fatal(last)
	}
	c.Key = "same"
	send(t, s, c)
	if last.ResumeID != "s" || last.Context != "" {
		t.Fatal(last)
	}
	if err := s.EditNote(ctx, "/project", "one", nil); err != nil {
		t.Fatal(err)
	}
	c.Key = "deleted"
	send(t, s, c)
	if last.ResumeID != "" || strings.Contains(last.Context, msg) {
		t.Fatal(last)
	}
}

func TestOnlyCurrentRunMayAsk(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	n := 0
	s := open(t, newStore(t), func(_ context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
		if h.Ask("earlier", "cmd", "cmd") || !h.Ask(r.Key, "cmd", "cmd") {
			t.Fatal("wrong approval")
		}
		cancel()
		if h.Ask(r.Key, "cmd", "cmd") {
			t.Fatal("approval after stop")
		}
		return agent.Result{}, ctx.Err()
	})
	o, err := s.Send(ctx, first("a"), agent.Hooks{Confirm: func(agent.Approval) agent.Decision { n++; return agent.Decision{Allow: true} }})
	if err != nil || o.Turn.Status != domain.Interrupted || n != 1 {
		t.Fatal(o, err, n)
	}
}

func TestRejectBadInput(t *testing.T) {
	s := open(t, newStore(t), func(context.Context, agent.Request, agent.Hooks) (agent.Result, error) {
		t.Fatal("unexpected execution")
		return agent.Result{}, nil
	})
	for _, c := range []usecase.Submit{{}, first("../../x"), {Key: "a", Text: "x", Thread: "id", Project: "/dir"}, {Key: "a", Text: "x", Thread: "missing"}, {Key: "a", Text: "ok", Project: "relative"}, {Key: "a", Text: "  ", Project: "/ok"}, {Key: "a", Text: "prompt", Project: "/ok", Provider: "missing"}, {Key: "a", Text: "prompt", Project: "/ok", Model: "--flag", Provider: "a"}} {
		if _, err := s.Send(t.Context(), c, agent.Hooks{}); err == nil {
			t.Fatal(c)
		}
	}
}
