package terminal

import (
	"context"
	"errors"

	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// Determine the destination before attaching permissions, history or memory.
// The owner still verifies the exact run ID when delivering a steer.
func (c Client) routeMessage(ctx context.Context, d dialogue, text string, detach bool) (host.Request, error) {
	q := host.Request{Op: host.Send, Detach: detach, Submit: usecase.Submit{Text: text}}
	switch {
	case d.fork:
		q.Submit.Parent = d.id
	case d.reuse != "":
		q.Submit.Parent, q.Submit.WorkspaceOnly = d.reuse, true
	case d.id == "":
		q.Submit.Worktree, q.Submit.Scratch, q.Submit.Base = d.worktree, d.scratch, d.base
		if !d.scratch {
			q.Submit.Project = d.dir
		}
	default:
		q.Submit.Thread = d.id
		if !detach && d.busy != "reject" {
			v, err := c.checkedStatus(ctx, d.id)
			if err != nil {
				return host.Request{}, err
			}
			if run := v.Thread.Active; run != "" {
				switch {
				case d.busy == "queue":
					q.Op = host.Enqueue
				case v.CanSteer:
					q.Op, q.Key = host.Steer, run
				default:
					return host.Request{}, errors.New("this run cannot be steered; use /queue add <message> to queue for the next turn")
				}
			}
		}
	}
	return q, nil
}

func (c Client) checkedStatus(ctx context.Context, id string) (*usecase.ThreadStatus, error) {
	r, err := c.API.Call(ctx, host.Request{Op: host.Status, Thread: id}, host.Events{})
	if err != nil {
		return nil, err
	}
	if r.Status == nil || r.Status.Thread.ID != id {
		return nil, usecase.ErrChanged
	}
	return r.Status, nil
}

func (c Client) checkPlanSteer(ctx context.Context, q host.Request) error {
	v, err := c.checkedStatus(ctx, q.Submit.Thread)
	if err != nil || !v.Thread.Plan || v.Thread.Active != q.Key {
		return errors.New("cannot steer a normal run with plan mode; use /queue add <message>")
	}
	return nil
}

type submissionOptions struct {
	key                               string
	directFork, configured, skipShell bool
	budget                            int
	mcp                               bool
}

// A steer is addressed to an existing run and never carries new privileges
// or context. A queued message can consume an explicit, non-bypass choice;
// session-wide DANGEROUS stays on locally while leaving queued items default.
func (d *dialogue) prepareSubmission(q *host.Request, opts submissionOptions) error {
	if q.Op == host.Enqueue || q.Op == host.Steer {
		if !d.access.dangerous && d.access.next == policy.Bypass {
			d.access.next = policy.Default
			return errors.New("cleared one-off permission override (cannot apply to queued or steered turns)")
		}
		if !d.files.Empty() {
			return usecase.ErrAttachmentDelivery
		}
		if !opts.skipShell && !d.shells.Empty() {
			return errors.New("cannot attach local shell output to a queued or steered turn (wait for the active run or run /shell --clear)")
		}
	}
	s := &q.Submit
	if q.Op == host.Steer {
		*s = usecase.Submit{Key: opts.key, Thread: s.Thread, Text: s.Text}
		return nil
	}
	if q.Op == host.Send && !opts.skipShell && !d.shells.Empty() {
		s.ShellContext = d.shells.PromptContext()
	}
	s.Files = d.files
	s.Key = opts.key
	s.Provider, s.Model, s.Effort = d.provider, d.model, d.effort
	s.IncludeMemory, s.IncludeGlobal, s.SkipMemory = d.share, d.global, d.skip
	s.Plan, s.HistoryBudget, s.MCP = d.access.plan, opts.budget, opts.mcp
	if q.Op == host.Enqueue {
		if d.access.dangerous {
			s.Permission = ""
		} else {
			s.Permission, d.access.next = d.access.next, ""
		}
	} else if !opts.directFork {
		d.access.apply(s)
		if opts.configured && s.Project != "" {
			s.ExpectedPermission = policy.Permission(d.access.saved.Name())
		}
	} else if d.access.dangerous && !d.access.plan {
		if s.Provider == "" || policy.Bypass.Validate(s.Provider) == nil {
			s.Permission = policy.Bypass
		}
	}
	return nil
}
