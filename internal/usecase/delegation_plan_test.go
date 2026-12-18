package usecase

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/catalog"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

type parentReader struct {
	parent domain.Thread
	found  bool
	err    error
}

func (r parentReader) Thread(context.Context, tx.ReadOnlyTx, string) (domain.Thread, bool, error) {
	return r.parent, r.found, r.err
}

func TestChildInheritsOnlyTheRequestedWorkspace(t *testing.T) {
	src := domain.Thread{ID: "parent", Project: "/repo", Active: "request", Workspace: domain.Workspace{Directory: "/work"}, Permission: policy.Auto, Head: 10, Prefix: "old"}
	reader := parentReader{parent: src, found: true}
	for _, newTree := range []bool{false, true} {
		child := domain.Thread{ID: "child"}
		origin := domain.Effect{Thread: src.ID, Key: src.Active}
		got, err := childWorkspace(t.Context(), tx.ReadOnly{}, reader, &child, Submit{Parent: src.ID, Worktree: newTree}, origin)
		want := domain.Thread{ID: "child", Parent: "parent", Project: "/repo", DelegatedBy: "request"}
		if !newTree {
			want.Workspace = src.Workspace
		}
		if err != nil || got != src || child != want {
			t.Fatal(newTree, got, err, child)
		}
	}
}

func TestChildWorkspaceRejectsAnInvalidOriginBeforeMutating(t *testing.T) {
	for _, kind := range []string{"read", "absent", "retired", "moved", "foreign", "archived"} {
		t.Run(kind, func(t *testing.T) {
			p := parentReader{found: true, parent: domain.Thread{ID: "p", Project: "/repo", Active: "run"}}
			want := domain.ErrStale
			c := Submit{Parent: "p"}
			origin := domain.Effect{Thread: "p", Key: "run"}
			switch kind {
			case "read":
				p.err = errors.New("read failure")
				want = p.err
			case "absent":
				p.found = false
			case "retired":
				p.parent.Active = ""
			case "moved":
				origin.Thread = "different"
			case "foreign":
				c.Parent = "other"
			case "archived":
				p.parent.Layout.Section = catalog.Archived
			}
			dst := domain.Thread{ID: "child"}
			_, err := childWorkspace(t.Context(), tx.ReadOnly{}, p, &dst, c, origin)
			if !errors.Is(err, want) || dst != (domain.Thread{ID: "child"}) {
				t.Fatal(dst, err)
			}
		})
	}
}

func delegation() (domain.Turn, domain.Thread, agent.ToolInput) {
	p := domain.Turn{Key: "run", Prompt: "not shared", At: policy.Anchor{Tools: policy.Tools{Enabled: true, Targets: "claude/opus,pi"}}}
	th := domain.Thread{ID: "parent", Project: "/repo", Permission: policy.Auto}
	a := agent.ToolInput{Target: "claude/opus", Task: "review"}
	return p, th, a
}

func TestChildApprovalDescribesExactlyWhatWillRun(t *testing.T) {
	for _, tc := range []struct {
		workspace             domain.Workspace
		requestTree, isolated bool
		base, dir             string
	}{
		{domain.Workspace{}, false, false, "", "/repo"},
		{domain.Workspace{Directory: "/scratch", Scratch: true}, false, false, "", "/scratch"},
		{domain.Workspace{}, true, true, "", "new Git worktree from /repo"},
		{domain.Workspace{Directory: "/managed", Branch: "feature"}, false, true, "feature", "new Git worktree from /repo"},
		{domain.Workspace{Checkpoints: true}, false, true, "", "new Git worktree from /repo"},
	} {
		p, th, input := delegation()
		th.Workspace, input.Worktree = tc.workspace, tc.requestTree
		child, q, err := planChild(p, th, input)
		// Keep retries compatible with receipts written before a restart.
		digest := sha256.Sum256(fmt.Appendf(nil, "run\x00claude/opus\x00%t\x00review", tc.isolated))
		id := fmt.Sprintf("child-%x", digest[:16])
		want := Submit{Parent: "parent", Key: id, Provider: "claude", Model: "opus", Text: "review", SkipMemory: true, Worktree: tc.isolated, Base: tc.base}
		approval := agent.Approval{Run: "run", Action: "delegate_task claude/opus [" + id + "]", Details: tc.dir + "\nreview"}
		if err != nil || child != want || q != approval {
			t.Fatal(tc, child, q, err)
		}
	}
}

func TestInvalidDelegationDoesNotReachApproval(t *testing.T) {
	for _, kind := range []string{"target", "empty", "invalid_text", "scratch", "canceled"} {
		p, th, a := delegation()
		ctx, cancel := context.WithCancel(t.Context())
		switch kind {
		case "target":
			a.Target = "codex"
		case "empty":
			a.Task = " "
		case "invalid_text":
			a.Task = "\xff"
		case "scratch":
			a.Worktree, th.Workspace.Scratch = true, true
		case "canceled":
			cancel()
		}
		hooks := agent.Hooks{Confirm: func(agent.Approval) agent.Decision { t.Fatal("unexpected approval", kind); return agent.Decision{} }}
		got, err := new(Service).delegate(ctx, p, th, hooks, a)
		cancel()
		if err == nil || !reflect.DeepEqual(got, agent.Child{}) {
			t.Fatal(kind, got, err)
		}
	}
}

func TestCancellationDuringApprovalPreventsChildDispatch(t *testing.T) {
	p, th, a := delegation()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	h := agent.Hooks{Confirm: func(agent.Approval) agent.Decision { cancel(); return agent.Decision{Allow: true} }}
	if v, err := new(Service).delegate(ctx, p, th, h, a); !errors.Is(err, ErrToolDenied) || !reflect.DeepEqual(v, agent.Child{}) {
		t.Fatal(v, err)
	}
}
