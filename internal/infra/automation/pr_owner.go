package automation

import (
	"context"
	"errors"

	"github.com/Koki-Taniguchi/hive/internal/catalog"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/prwatch"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

type RepairWorkspace struct {
	Directory string
	Branch    string
	Busy      bool
}

type RepairResolver interface {
	RepairWorkspace(ctx context.Context, watcher, owner string) (RepairWorkspace, error)
}

type CheckoutReader func(ctx context.Context, dir string) (branch, head string, err error)

// A delegated agent may receive work from its own parent, but never starts a
// watch. A normal thread can also own a separate worktree in the same project.
func (d HostDispatcher) RepairWorkspace(ctx context.Context, watcher, owner string) (RepairWorkspace, error) {
	status := func(id string) (*usecase.ThreadStatus, error) {
		if d.Host == nil || !domain.ValidKey(id) {
			return nil, errors.New("missing PR repair thread")
		}
		r, err := d.Host.Call(ctx, host.Request{Op: host.Status, Thread: id}, host.Events{})
		if err != nil {
			return nil, err
		}
		if r.Status == nil || r.Status.Thread.ID != id {
			return nil, usecase.ErrChanged
		}
		th := r.Status.Thread
		if th.Layout.Section == catalog.Archived || th.Layout.Section == catalog.Settled || !domain.ValidProject(th.Project) {
			return nil, errors.New("PR repair needs an active project thread")
		}
		return r.Status, nil
	}
	parent, err := status(watcher)
	if err != nil {
		return RepairWorkspace{}, err
	}
	if parent.Thread.DelegatedBy != "" {
		return RepairWorkspace{}, prwatch.ErrSubagent
	}
	target := parent
	if owner != watcher {
		target, err = status(owner)
		if err != nil {
			return RepairWorkspace{}, err
		}
	}
	t := target.Thread
	if t.Project != parent.Thread.Project || t.DelegatedBy != "" && t.Parent != watcher {
		return RepairWorkspace{}, errors.New("select an owner in this project or a child of the watching thread")
	}
	if t.Plan || t.Workspace.Scratch || !domain.ValidProject(t.Dir()) {
		return RepairWorkspace{}, errors.New("PR repair needs a writable project checkout outside plan mode")
	}
	return RepairWorkspace{Directory: t.Dir(), Branch: t.Workspace.Branch, Busy: t.Active != "" || target.Waiting > 0 || target.Paused}, nil
}

func CheckRepairCheckout(ctx context.Context, target RepairWorkspace, snap prwatch.Snapshot, read CheckoutReader) error {
	if read == nil || target.Directory == "" || snap.HeadBranch == "" || snap.HeadSHA == "" || snap.State != prwatch.StateOpen || snap.Incomplete {
		return errors.New("cannot verify the PR head and checks for repair")
	}
	branch, sha, err := read(ctx, target.Directory)
	if err != nil {
		return err
	}
	if branch != snap.HeadBranch || target.Branch != "" && target.Branch != branch {
		return errors.New("the repair owner's checkout is on a different branch")
	}
	if sha != snap.HeadSHA {
		return errors.New("the repair owner's checkout does not match the PR head")
	}
	return nil
}
