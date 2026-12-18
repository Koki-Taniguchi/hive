package usecase

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/catalog"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
)

type threadReader interface {
	Thread(context.Context, tx.ReadOnlyTx, string) (domain.Thread, bool, error)
}

// Only the process holding the parent's lease can create a child. Do not
// import the parent's messages, grant, native session or automatic memory.
func childWorkspace(ctx context.Context, r tx.ReadOnlyTx, src threadReader, t *domain.Thread, c Submit, origin domain.Effect) (domain.Thread, error) {
	p, ok, err := src.Thread(ctx, r, origin.Thread)
	if err != nil {
		return p, err
	}
	if !ok || p.Active != origin.Key || p.ID != origin.Thread || p.ID != c.Parent || p.Layout.Section == catalog.Archived {
		return p, domain.ErrStale
	}
	t.Project, t.Parent, t.DelegatedBy = p.Project, p.ID, origin.Key
	if !c.Worktree {
		t.Workspace = p.Workspace
	}
	return p, nil
}

// MCP requests may arrive while the native CLI is streaming its answer.
// The text stream and the IPC request/response pair share one lock.
func serializeHooks(h agent.Hooks, ioGate sync.Locker) agent.Hooks {
	confirm, write, input := h.Confirm, h.Text, h.Input
	if input != nil {
		h.Input = func(q agent.Question) []string {
			ioGate.Lock()
			defer ioGate.Unlock()
			return input(q)
		}
	}
	if confirm != nil {
		h.Confirm = func(a agent.Approval) agent.Decision {
			ioGate.Lock()
			defer ioGate.Unlock()
			return confirm(a)
		}
	}
	if write != nil {
		h.Text = func(msg string) { ioGate.Lock(); defer ioGate.Unlock(); write(msg) }
	}
	if emit := h.Activity; emit != nil {
		h.Activity = func(e activity.Event) { ioGate.Lock(); defer ioGate.Unlock(); emit(e) }
	}
	return h
}

func (s *Service) bindDelegation(ctx context.Context, d *dispatch, h agent.Hooks, ioGate sync.Locker) agent.Hooks {
	hooks := serializeHooks(h, ioGate)
	turn, thread := d.outcome.Turn, d.before
	deliver := agent.Delegate(func(call context.Context, a agent.ToolInput) (agent.Child, error) {
		run, cancel := context.WithCancel(ctx)
		defer cancel()
		stop := context.AfterFunc(call, cancel)
		defer stop()
		if call.Err() != nil {
			return agent.Child{}, call.Err()
		}
		return s.delegate(run, turn, thread, hooks, a)
	})
	d.request.Delegate = &deliver
	return hooks
}

// Derive the exact submission and the approval shown to the user together.
// Neither the parent prompt nor its permissions are copied to the child.
func planChild(parent domain.Turn, t domain.Thread, a agent.ToolInput) (Submit, agent.Approval, error) {
	if !a.CanDelegate(parent.At.Tools.Targets) || domain.ValidatePrompt(a.Task) != nil {
		return Submit{}, agent.Approval{}, ErrToolDenied
	}
	provider, model, _ := strings.Cut(a.Target, "/")
	isolated := a.Worktree || t.Workspace.Captures()
	if isolated && t.Workspace.Scratch {
		return Submit{}, agent.Approval{}, errors.New("scratch cannot be forked as a Git worktree")
	}
	// Identical tool retries in the same parent run use the same receipt.
	digest := sha256.Sum256(fmt.Appendf(nil, "%s\x00%s\x00%t\x00%s", parent.Key, a.Target, isolated, a.Task))
	id := "child-" + hex.EncodeToString(digest[:16])
	dir := t.Dir()
	base := ""
	if isolated {
		base = t.Workspace.Branch
		dir = "new Git worktree from " + t.Project
	}
	action := fmt.Sprintf("delegate_task %s [%s]", a.Target, id)
	child := Submit{Parent: t.ID, Key: id, Provider: provider, Model: model, Text: a.Task, SkipMemory: true, Worktree: isolated, Base: base}
	return child, agent.Approval{Run: parent.Key, Action: action, Details: dir + "\n" + a.Task}, nil
}

func childHooks(h agent.Hooks, approval agent.Approval) agent.Hooks {
	return agent.Hooks{
		Input: func(q agent.Question) []string {
			q.Run, q.Origin = approval.Run, approval.Action+" / "+q.Origin
			return h.Answer(q)
		},
		Confirm: func(q agent.Approval) agent.Decision {
			q.Run, q.Action = approval.Run, approval.Action+" / "+q.Action
			return h.Review(q)
		}}
}

func (s *Service) delegate(ctx context.Context, parent domain.Turn, t domain.Thread, h agent.Hooks, a agent.ToolInput) (agent.Child, error) {
	if ctx.Err() != nil {
		return agent.Child{}, ErrToolDenied
	}
	child, approval, err := planChild(parent, t, a)
	if err != nil {
		return agent.Child{}, err
	}
	if !h.Review(approval).Allow || ctx.Err() != nil {
		return agent.Child{}, ErrToolDenied
	}
	result, err := s.send(ctx, child, childHooks(h, approval), "", domain.Effect{Thread: t.ID, Key: parent.Key})
	if err != nil {
		return agent.Child{}, err
	}
	return childResult(result.Turn), nil
}

func childResult(v domain.Turn) agent.Child {
	body := textPrefix(v.Reply.Text, 32*1024)
	return agent.Child{Thread: v.At.Thread, Status: string(v.Status), Text: body, Truncated: len(body) != len(v.Reply.Text)}
}
