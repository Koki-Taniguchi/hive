package usecase_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

type testWork struct {
	fail     string
	created  int
	prepared []domain.Thread
	captures []string
}

func (w *testWork) Prepare(ctx context.Context, th domain.Thread, create bool) error {
	w.prepared = append(w.prepared, th)
	if create {
		w.created++
	}
	if w.fail == "prepare" {
		return errStorage
	}
	return nil
}
func (w *testWork) Capture(ctx context.Context, t domain.Thread, run, phase string) (domain.Snapshot, error) {
	w.captures = append(w.captures, phase)
	if w.fail == phase {
		return domain.Snapshot{}, errStorage
	}
	return domain.Snapshot{Head: "base", Tree: phase}, nil
}
func (w *testWork) Restore(ctx context.Context, t domain.Thread, s domain.Snapshot) error {
	if w.fail == "restore" {
		return errStorage
	}
	return nil
}

func (w *testWork) Inspect(ctx context.Context, t domain.Thread, q domain.Inspection, turn domain.Turn) (string, error) {
	return t.Dir() + ":" + turn.After.Tree, nil
}

func TestWorkspaceAdmissionAndIsolation(t *testing.T) {
	ctx, fixture := t.Context(), newStore(t)
	var req agent.Request
	f := func(ctx context.Context, q agent.Request, _ agent.Hooks) (agent.Result, error) {
		req = q
		return agent.Result{Session: "native"}, nil
	}
	s, other := open(t, fixture, f), open(t, fixture, f)
	w := &testWork{}
	s.Workspaces, s.Home = w, testHome
	n := "shared config"
	if err := s.EditNote(ctx, "/project", "rule", &n); err != nil {
		t.Fatal(err)
	}
	a := first("a")
	a.Worktree, a.IncludeMemory = true, true
	u := send(t, s, a)
	want := filepath.Join(testHome, "worktrees", "a")
	if req.Dir != want || !strings.Contains(req.Context, n) || u.Turn.At.Project != "/project" || u.Turn.At.Directory != want || u.Turn.Before.Tree != "before" || u.Turn.After.Tree != "after" {
		t.Fatal(u, req)
	}
	if !send(t, s, a).Replayed || w.created != 1 || len(w.captures) != 2 {
		t.Fatal(w)
	}
	line, err := other.Show(ctx, "a")
	if err != nil || line.Thread.Workspace.Branch != "hive/a" || line.Thread.Workspace.Base != "base" {
		t.Fatal(line, err)
	}
	q := domain.Inspection{Action: "diff", Source: "turn"}
	if got, err := s.Inspect(ctx, "a", "a", q); err != nil || got != want+":after" {
		t.Fatal(got, err)
	}
	b := usecase.Submit{Thread: "a", Key: "b", Text: "next", IncludeMemory: true}
	send(t, s, b)
	if req.Dir != want || req.ResumeID != "native" || w.created != 1 {
		t.Fatal(req)
	}
	b.Key = "next"
	if x := send(t, other, b); x.Turn.Status != domain.Failed {
		t.Fatal(x)
	}
	if _, err = other.Inspect(ctx, "a", "a", q); err == nil {
		t.Fatal("no workspace adapter")
	}
	if s.Move(ctx, "a", "relative") == nil {
		t.Fatal("bad move")
	}
	if err = s.Move(ctx, "a", "/other"); err != nil {
		t.Fatal(err)
	}
	if err = s.Move(ctx, "a", "/other"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Inspect(ctx, "a", "a", q); !errors.Is(err, domain.ErrMissing) {
		t.Fatal("prior checkout", err)
	}
	b.Key = "moved"
	x := send(t, s, b)
	if req.Context != "" || req.ResumeID != "" || req.Dir != "/other" || x.Turn.At.Epoch != 2 {
		t.Fatal(req, x)
	}
	scratch := first("scratch")
	scratch.Project, scratch.Scratch = "", true
	send(t, s, scratch)
	if req.Dir != filepath.Join(testHome, "scratch", "1970-01-01-scratch") {
		t.Fatal(req.Dir)
	}
}

func TestWorkspaceFailureIsNeverResent(t *testing.T) {
	for _, phase := range []string{"prepare", "before", "after", "persist"} {
		t.Run(phase, func(t *testing.T) {
			fixture := newStore(t)
			calls := 0
			w := &testWork{fail: phase}
			s := open(t, fixture, func(ctx context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
				line, err := open(t, fixture, nil).Show(ctx, "a")
				if err != nil || line.Turns[0].Before.Tree != "before" {
					t.Fatal(line, err)
				}
				calls++
				return agent.Result{Text: "done"}, nil
			})
			s.Workspaces, s.Home = w, testHome
			if phase == "persist" {
				s = inject(s, "saveTurn", 2)
			}
			a := first("a")
			a.Checkpoints = true
			x := send(t, s, a)
			if !send(t, s, a).Replayed || w.created != 1 {
				t.Fatal(x, w)
			}
			if phase == "after" {
				if calls != 1 || x.Turn.CaptureError == "" || x.Turn.Status != domain.Completed || x.Turn.Reply.Text != "done" {
					t.Fatal(x)
				}
			} else if calls != 0 || x.Turn.Status != domain.Failed {
				t.Fatal(x)
			}
		})
	}
}
func TestWorkspaceValidationAndLock(t *testing.T) {
	s := open(t, newStore(t), nil)
	ctx := t.Context()
	for _, v := range []usecase.Submit{{Scratch: true, Project: "/x"}, {Thread: "t", Worktree: true}, {Project: "/x", Branch: "x"}, {Project: "/x", Worktree: true, Base: "--etc"}, {Scratch: true, Checkpoints: true}, {Project: "/x", Worktree: true}} {
		v.Key, v.Text, v.Provider = "a", "q", "a"
		if _, err := s.Send(ctx, v, agent.Hooks{}); err == nil {
			t.Fatal(v)
		}
	}
	held, ok, err := s.Locks.TryWorkspace(ctx, "/project", true)
	if err != nil || !ok {
		t.Fatal(err)
	}
	defer held()
	if _, err := s.Send(ctx, first("a"), agent.Hooks{}); !errors.Is(err, usecase.ErrWorkspaceBusy) {
		t.Fatal(err)
	}
}
