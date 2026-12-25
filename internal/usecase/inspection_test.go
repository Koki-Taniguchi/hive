package usecase_test

import (
	"context"
	"errors"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestInspectTurnRequiresTheOriginalCheckoutAndRequest(t *testing.T) {
	s := idleService(t)
	s.Workspaces = &testWork{}
	th := assertContext(t, s, "root")
	th.Workspace.Directory = "/checkout"
	saveThread(t, s, th)
	q := domain.Inspection{Action: "diff", Source: "turn"}
	for _, kind := range []string{"valid", "missing", "wrong_thread", "wrong_project", "wrong_directory", "wrong_request"} {
		t.Run(kind, func(t *testing.T) {
			v := domain.Turn{Key: "one", At: th.Anchor(th.Target, 0), After: domain.Snapshot{Tree: "after"}}
			switch kind {
			case "wrong_thread":
				v.At.Thread = "another"
			case "wrong_project":
				v.At.Project = "/other"
			case "wrong_directory":
				v.At.Directory = "/worktree"
			case "wrong_request":
				v.Key = "other"
			}
			lookup := *s
			lookup.Conversation = turnSnapshot{Conversation: s.Conversation, turn: v, found: kind != "missing"}
			got, err := lookup.Inspect(t.Context(), "root", "one", q)
			if kind == "valid" {
				if err != nil || got != "/checkout:after" {
					t.Fatal(got, err)
				}
			} else if !errors.Is(err, domain.ErrMissing) || got != "" {
				t.Fatal(got, err)
			}
		})
	}
}

func TestInspectOnlyReadsTheSelectedSource(t *testing.T) {
	ctx := t.Context()
	s := idleService(t)
	s.Workspaces = &testWork{}
	for _, source := range []string{"working", "base", "commit"} {
		q := domain.Inspection{Action: "diff", Source: source}
		if v, err := inject(s, "turn", 1).Inspect(ctx, "root", "", q); err != nil || v != "/project:" {
			t.Fatal(source, v, err)
		}
	}
	q := domain.Inspection{Action: "diff", Source: "turn"}
	for _, method := range []string{"turn", "thread"} {
		if _, err := inject(s, method, 1).Inspect(ctx, "root", "a", q); !errors.Is(err, errStorage) {
			t.Fatal(method, err)
		}
	}
	if _, err := inject(s, "turn", 1).Inspect(ctx, "missing", "a", q); !errors.Is(err, domain.ErrMissing) {
		t.Fatal(err)
	}
	if _, err := s.Inspect(ctx, "root", "unknown", q); !errors.Is(err, domain.ErrMissing) {
		t.Fatal(err)
	}
}

func TestWorkspaceRejectedBeforeLockOrPrepare(t *testing.T) {
	for _, tc := range []struct {
		home    string
		missing bool
	}{{"relative", false}, {testHome, true}} {
		s := open(t, newStore(t), nil)
		work := new(testWork)
		s.Home = tc.home
		if !tc.missing {
			s.Workspaces = work
		}
		c := first("new")
		c.Worktree = true
		if _, err := inject(s, "workspace", 1).Send(t.Context(), c, agent.Hooks{}); err == nil || errors.Is(err, errStorage) || len(work.prepared) != 0 {
			t.Fatal(tc, err, work)
		}
	}
}

func TestForkWorkspaceCreationHasExplicitBranchAndBase(t *testing.T) {
	s := open(t, newStore(t), func(context.Context, agent.Request, agent.Hooks) (agent.Result, error) { return agent.Result{}, nil })
	w := new(testWork)
	s.Workspaces, s.Home = w, testHome
	c := first("root")
	c.Checkpoints = true
	send(t, s, c)
	send(t, s, usecase.Submit{Parent: "root", Key: "shared", Text: "fork"})
	if w.created != 1 || len(w.prepared) != 2 || !w.prepared[1].Workspace.Checkpoints || w.prepared[1].Dir() != "/project" {
		t.Fatal(w)
	}
	send(t, s, usecase.Submit{Parent: "root", Key: "separate", Text: "fork", Worktree: true, Branch: "review", Base: "main"})
	want := domain.Workspace{Directory: testHome + "/worktrees/separate", Branch: "review", Base: "main"}
	if w.created != 2 || len(w.prepared) != 3 || w.prepared[2].Workspace != want {
		t.Fatal(w)
	}
	// Prune would take it for a review copy and delete the user's work.
	if _, err := s.Send(t.Context(), usecase.Submit{Parent: "root", Key: "child-x", Text: "fork", Worktree: true, Branch: usecase.CopyBranch("child-x")}, agent.Hooks{}); err == nil || w.created != 2 {
		t.Fatal(err, w)
	}
}
