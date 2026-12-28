// Package automation implements durable storage and background daemon loops
// for Stage 4 features: scheduled tasks (CFG-09), PR monitoring (SCM-11),
// and webhooks (CFG-10).
package automation

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/catalog"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/queue"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// DispatchRequest is a normalized request to deliver an automated prompt
// (from a scheduled task, PR watch wake, or webhook) into a hive thread.
type DispatchRequest struct {
	ThreadID     string
	FreshSession bool
	SteerIfBusy  bool
	Project      string
	Prompt       string
	Provider     string
	Model        string
	Effort       string
	Mode         string
	Key          string
}

// DispatchResult reports the thread and assistant reply produced by a dispatch.
type DispatchResult struct {
	ThreadID string
	Reply    string
	Steered  bool
	Enqueued bool
	Failure  string // why a turn that was sent did not complete
	Running  bool   // the turn has not ended, or nobody knows if it has
}

// Dispatcher executes automated turns against a hive host or test double.
type Dispatcher interface {
	Dispatch(ctx context.Context, req DispatchRequest) (DispatchResult, error)
}

// ThreadInspector checks whether a thread is stopped, settled, or archived,
// and whether it is a delegated subagent (SUB-06, SCM-11).
type ThreadInspector interface {
	ThreadInactive(ctx context.Context, threadID string) (inactive bool, isSubagent bool, err error)
}

// HostDispatcher routes DispatchRequests through a host.Executor.
type HostDispatcher struct {
	Host host.Executor
}

func (d HostDispatcher) ThreadInactive(ctx context.Context, threadID string) (bool, bool, error) {
	if d.Host == nil || strings.TrimSpace(threadID) == "" {
		return false, false, nil
	}
	st, err := d.Host.Call(ctx, host.Request{Op: host.Status, Thread: threadID}, host.Events{})
	if err != nil {
		if errors.Is(err, domain.ErrMissing) {
			return true, false, nil
		}
		return false, false, err
	}
	if st.Status == nil {
		return false, false, nil
	}
	th := st.Status.Thread
	isSubagent := th.DelegatedBy != ""
	inactive := th.Layout.Section == catalog.Archived || th.Layout.Section == catalog.Settled
	return inactive, isSubagent, nil
}

func (d HostDispatcher) Dispatch(ctx context.Context, req DispatchRequest) (DispatchResult, error) {
	if d.Host == nil {
		return DispatchResult{}, errors.New("automation dispatcher has no host")
	}
	key := strings.TrimSpace(req.Key)
	if key == "" {
		key = newID("run")
	}
	perm, plan := parseMode(req.Mode)

	if req.ThreadID != "" {
		// The first try may have started a conversation of its own, named after
		// the key, before another run was bound to the task.
		res, err := d.Host.Call(ctx, host.Request{Op: host.Follow, Thread: key, Key: key}, host.Events{})
		if err != nil && !errors.Is(err, domain.ErrStale) { // no such run
			return DispatchResult{}, err
		}
		if res.Outcome != nil {
			return turnResult(key, res.Outcome.Turn), nil
		}
	}
	// TargetFreshSession resets the provider session while keeping the same
	// thread. The key keeps the finished turn if this is a retry.
	if req.FreshSession && req.ThreadID != "" {
		if _, err := d.Host.Call(ctx, host.Request{Op: host.Clear, Thread: req.ThreadID, Key: key}, host.Events{}); err != nil {
			return DispatchResult{}, err
		}
	}

	submit := usecase.Submit{
		Key:        key,
		Thread:     req.ThreadID,
		Project:    req.Project,
		Provider:   req.Provider,
		Model:      req.Model,
		Effort:     policy.Effort(strings.TrimSpace(req.Effort)),
		Permission: perm,
		Plan:       plan,
		Text:       req.Prompt,
	}
	// The journal owns an existing thread's project and worktree. Passing
	// both identifiers would cause submission validation to reject the wake.
	if submit.Thread != "" {
		submit.Project = ""
	}

	// If SteerIfBusy is set and the thread currently has a steerable active turn, try steering first.
	if req.SteerIfBusy && req.ThreadID != "" {
		st, err := d.Host.Call(ctx, host.Request{Op: host.Status, Thread: req.ThreadID}, host.Events{})
		if err == nil && st.Status != nil && st.Status.CanSteer && st.Status.Thread.Active != "" {
			res, steerErr := d.Host.Call(ctx, host.Request{
				Op:     host.Steer,
				Key:    st.Status.Thread.Active,
				Submit: submit,
			}, host.Events{})
			if steerErr == nil && res.Steered != nil && !res.Steered.Rejected() {
				return DispatchResult{ThreadID: req.ThreadID, Steered: true}, nil
			}
		}
	}

	// When a thread already exists, enqueue onto its server queue if running under hive serve.
	if req.ThreadID != "" {
		enq, err := d.Host.Call(ctx, host.Request{Op: host.Enqueue, Submit: submit}, host.Events{})
		if err == nil && enq.Enqueued != nil {
			return DispatchResult{ThreadID: enq.Enqueued.Thread, Enqueued: true}, nil
		}
		if err != nil && !errors.Is(err, queue.ErrOwner) {
			return DispatchResult{}, err
		}
	}

	res, err := d.Host.Call(ctx, host.Request{Op: host.Send, Submit: submit}, host.Events{})
	if err != nil {
		// Only an earlier try can be busy with a conversation named after the key.
		busy := req.ThreadID == "" && errors.Is(err, domain.ErrBusy)
		return DispatchResult{Running: busy || errors.Is(err, host.ErrLost)}, err
	}
	if res.Outcome == nil {
		return DispatchResult{ThreadID: submit.ThreadID()}, nil
	}
	return turnResult(cmp.Or(res.Outcome.Turn.At.Thread, submit.ThreadID()), res.Outcome.Turn), nil
}

func turnResult(thread string, t domain.Turn) DispatchResult {
	out := DispatchResult{ThreadID: thread, Reply: t.Reply.Text, Running: t.Status == domain.Running}
	if t.Status == domain.Failed || t.Status == domain.Interrupted {
		out.Failure = cmp.Or(t.Failure, string(t.Status))
	}
	return out
}

func parseMode(raw string) (policy.Permission, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "plan":
		return "", true
	case "accept-edits", "accept_edits", "acceptedits", "edits":
		return policy.AcceptEdits, false
	case "workspace-write", "workspace_write":
		return policy.WorkspaceWrite, false
	case "auto":
		return policy.Auto, false
	case "full-access", "full_access", "bypass", "bypasspermissions", "dangerous":
		return policy.Bypass, false
	case "default":
		return policy.Default, false
	default:
		return "", false
	}
}

func newID(prefix string) string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	if prefix == "" {
		return hex.EncodeToString(b[:])
	}
	return prefix + "_" + hex.EncodeToString(b[:])
}
