package usecase_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/catalog"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func assertContext(t *testing.T, s *usecase.Service, id string, keys ...string) domain.Thread {
	t.Helper()
	v, err := s.Context(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, x := range v.Turns {
		got = append(got, x.Key)
	}
	if !slices.Equal(got, keys) {
		t.Fatal(got, keys)
	}
	return v.Thread
}
func TestFrozenForksAndRewinds(t *testing.T) {
	ctx, fixture := t.Context(), newStore(t)
	var req agent.Request
	f := runFunc(func(ctx context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
		req = r
		return agent.Result{Text: "reply-" + r.Key, Session: "native"}, nil
	})
	s := open(t, fixture, f)
	send(t, s, first("root"))
	send(t, s, follow("two"))
	send(t, s, follow("three"))
	fork := usecase.Submit{Key: "child", Parent: "root", AtTurn: "two", Text: "question", Provider: "b"}
	o := send(t, s, fork)
	if o.Turn.Route != policy.Handoff || req.ResumeID != "" || !strings.Contains(req.Context, "reply-two") || strings.Contains(req.Context, "three") {
		t.Fatal(o, req)
	}
	send(t, s, follow("four"))
	if !send(t, s, fork).Replayed {
		t.Fatal("fork replay")
	}
	child := assertContext(t, s, "child", "root", "two", "child")
	if child.Parent != "root" || child.Project != "/project" || child.Target.Provider != "b" {
		t.Fatal(child)
	}
	if err := s.Rewind(ctx, "root", "two", usecase.Rewind{}); err != nil {
		t.Fatal(err)
	}
	assertContext(t, s, "root", "root", "two")
	if v := send(t, s, follow("five")); v.Turn.Route != policy.Handoff || req.ResumeID != "" || strings.Contains(req.Context, "four") {
		t.Fatal(req)
	}
	if v := send(t, s, follow("six")); v.Turn.Route != policy.Resume {
		t.Fatal(v)
	}
	if err := s.Rewind(ctx, "root", "five", usecase.Rewind{Before: true}); err != nil {
		t.Fatal(err)
	}
	assertContext(t, s, "root", "root", "two")
	if err := s.Clear(ctx, "root"); err != nil {
		t.Fatal(err)
	}
	assertContext(t, s, "root")
	if line, err := s.Show(ctx, "root"); err != nil || len(line.Turns) != 6 {
		t.Fatal(line, err)
	}
	if err := s.Move(ctx, "root", "/elsewhere"); err != nil {
		t.Fatal(err)
	}
	s = open(t, fixture, f)
	assertContext(t, s, "child", "root", "two", "child")
	send(t, s, usecase.Submit{Key: "grand", Parent: "child", Text: "hello"})
	assertContext(t, s, "grand", "root", "two", "child", "grand")
	if err := s.Rewind(ctx, "grand", "root", usecase.Rewind{Before: true}); err != nil {
		t.Fatal(err)
	}
	assertContext(t, s, "grand")
	if o := send(t, s, usecase.Submit{Thread: "grand", Key: "start", Text: "x"}); o.Turn.Route != policy.Fresh || req.Context != "" {
		t.Fatal(o, req)
	}
}

func TestCleanStartInExistingWorktree(t *testing.T) {
	fixture := newStore(t)
	var req agent.Request
	s := open(t, fixture, func(_ context.Context, r agent.Request, _ agent.Hooks) (agent.Result, error) {
		req = r
		return agent.Result{Session: "original", Text: "earlier"}, nil
	})
	s.Home, s.Workspaces = testHome, &testWork{}
	v := first("root")
	v.Worktree = true
	send(t, s, v)
	old := assertContext(t, s, "root", "root")
	clean := usecase.Submit{Key: "empty", Text: "next", Parent: "root", WorkspaceOnly: true}
	o := send(t, s, clean)
	next := assertContext(t, s, "empty", "empty")
	if o.Turn.Route != policy.Fresh || next.Workspace != old.Workspace || next.Parent != "" || next.Prefix != "" || req.Context != "" || req.ResumeID != "" || req.Dir != old.Dir() {
		t.Fatal(next, req)
	}
	assertContext(t, s, "root", "root")
	clean.AtTurn = "root"
	if _, err := s.Send(t.Context(), clean, agent.Hooks{}); err == nil || errors.Is(err, domain.ErrConflict) {
		t.Fatal(err)
	}
}
func TestRewindRefusalsAndConflicts(t *testing.T) {
	ctx := t.Context()
	s := open(t, newStore(t), func(ctx context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
		return agent.Result{}, nil
	})
	send(t, s, first("root"))
	for _, a := range []usecase.Submit{{Parent: "no"}, {Parent: "root", AtTurn: "absent"}, {Parent: "root", Project: "/p"}, {Parent: "fork"}, {Parent: "root", Thread: "root"}, {AtTurn: "root"}, {Parent: "?", AtTurn: "?"}, {Parent: "root", Scratch: true}} {
		a.Key, a.Text = "fork", "ask"
		if _, err := s.Send(ctx, a, agent.Hooks{}); err == nil {
			t.Fatal(a)
		}
	}
	if _, err := s.Context(ctx, "invalid"); !errors.Is(err, domain.ErrMissing) {
		t.Fatal(err)
	}
	if _, err := inject(s, "thread", 1).Context(ctx, "root"); !errors.Is(err, errStorage) {
		t.Fatal(err)
	}
	opts := usecase.Rewind{}
	for _, id := range []string{"?", "absent"} {
		if err := s.Rewind(ctx, id, "root", opts); !errors.Is(err, domain.ErrMissing) {
			t.Fatal(err)
		}
	}
	if err := s.Rewind(ctx, "root", "absent", opts); !errors.Is(err, domain.ErrMissing) {
		t.Fatal(err)
	}
	if err := s.Rewind(ctx, "root", "root", usecase.Rewind{Files: true}); err == nil {
		t.Fatal("rewound unmanaged project")
	}
	for _, tt := range []struct {
		name string
		n    int
	}{{"lock", 1}, {"thread", 1}, {"history", 1}, {"thread", 2}, {"saveThread", 1}} {
		if err := inject(s, tt.name, tt.n).Rewind(ctx, "root", "root", opts); !errors.Is(err, errStorage) {
			t.Fatal(tt, err)
		}
	}
	unlock, _, _ := s.Locks.TryThreadLock(ctx, "root")
	if err := s.Rewind(ctx, "root", "root", opts); !errors.Is(err, domain.ErrBusy) {
		t.Fatal(err)
	}
	unlock()
	for _, tt := range []struct {
		name string
		n    int
	}{{"thread", 2}, {"thread", 4}, {"history", 1}} {
		if _, err := inject(s, tt.name, tt.n).Send(ctx, usecase.Submit{Key: "x", Text: "fork", Parent: "root"}, agent.Hooks{}); !errors.Is(err, errStorage) {
			t.Fatal(tt, err)
		}
	}
	if err := inject(s, "stale", 2).Rewind(ctx, "root", "root", opts); !errors.Is(err, usecase.ErrChanged) {
		t.Fatal(err)
	}
	queueItems(t, s, "queued")
	if err := s.Rewind(ctx, "root", "root", opts); !errors.Is(err, usecase.ErrWaiting) {
		t.Fatal(err)
	}
	if err := s.ChangeQueue(ctx, "root", "S", usecase.QueueChange{Action: "cancel", Key: "queued"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Organize(ctx, "root", usecase.ThreadChange{Action: "archive"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Rewind(ctx, "root", "root", opts); !errors.Is(err, catalog.ErrArchived) {
		t.Fatal(err)
	}
}

func TestFileRewindCannotTrampleAnotherCheckout(t *testing.T) {
	ctx, fixture := t.Context(), newStore(t)
	w := &testWork{}
	s := open(t, fixture, func(ctx context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
		return agent.Result{}, nil
	})
	s.Workspaces, s.Home = w, testHome
	a := first("root")
	a.Worktree = true
	send(t, s, a)
	old := assertContext(t, s, "root", "root")
	opts := usecase.Rewind{Files: true}
	for _, n := range []int{1, 2} {
		if err := inject(s, "threads", n).Rewind(ctx, "root", "root", opts); !errors.Is(err, errStorage) {
			t.Fatal(n, err)
		}
	}
	free, _, _ := s.Locks.TryWorkspace(ctx, old.Dir(), false)
	if err := s.Rewind(ctx, "root", "root", opts); !errors.Is(err, usecase.ErrWorkspaceBusy) {
		t.Fatal(err)
	}
	free()
	w.fail = "restore"
	if err := s.Rewind(ctx, "root", "root", opts); !errors.Is(err, errStorage) {
		t.Fatal(err)
	}
	if got := assertContext(t, s, "root", "root"); got != old {
		t.Fatal(got, old)
	}
	w.fail = ""
	if err := s.Rewind(ctx, "root", "root", opts); err != nil {
		t.Fatal(err)
	}
	next := assertContext(t, s, "root", "root")
	if next.Dir() == old.Dir() || next.Workspace.Base != "base" || next.Epoch != 2 {
		t.Fatal(next)
	}
	send(t, s, usecase.Submit{Key: "fork", Parent: "root", Text: "q"})
	if err := s.Rewind(ctx, "root", "root", opts); !errors.Is(err, usecase.ErrWorkspaceBusy) {
		t.Fatal(err)
	}
	if _, err := inject(s, "turn", 1).Context(ctx, "fork"); !errors.Is(err, errStorage) {
		t.Fatal(err)
	}
	if _, err := inject(s, "missing", 1).Context(ctx, "fork"); !errors.Is(err, domain.ErrStale) {
		t.Fatal(err)
	}
}
