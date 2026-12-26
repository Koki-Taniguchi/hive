package usecase

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
)

type Workspaces interface {
	Prepare(context.Context, domain.Thread, bool) error
	Capture(context.Context, domain.Thread, string, string) (domain.Snapshot, error)
	Inspect(context.Context, domain.Thread, domain.Inspection, domain.Turn) (string, error)
	Restore(context.Context, domain.Thread, domain.Snapshot) error
}

// WorkspaceRemover is an optional extension implemented by Workspaces adapters
// that support cleaning up disposable managed child worktrees.
type WorkspaceRemover interface {
	Remove(context.Context, domain.Thread) error
	// Untouched reports whether a removal loses no change that is not committed,
	// not even a staged one or an ignored file.
	Untouched(context.Context, domain.Thread) (bool, error)
}

// WorkspaceCopier is an optional extension implemented by Workspaces adapters
// that can start a worktree with the uncommitted files of another directory.
type WorkspaceCopier interface {
	// CopyBase returns the commit of dir, and fails if dir cannot be copied.
	CopyBase(ctx context.Context, dir string) (commit string, err error)
	// Copy creates the worktree of t at its base with the current files of dir.
	Copy(ctx context.Context, dir string, t domain.Thread) error
}

// CopyBranch names the branch of a child's disposable copy. The name also
// tells a copy from a worktree that holds work of its own.
func CopyBranch(id string) string { return "hive/" + id + "-copy" }

func isCopy(t domain.Thread) bool { return t.Workspace.Branch == CopyBranch(t.ID) }

// WorktreeSummary reports changed files and diff stats for a child worktree.
type WorktreeSummary struct {
	Worktree     string
	ChangedFiles []string
	DiffStat     string
}

// WorktreeMergeResult reports the outcome of integrating a child worktree.
type WorktreeMergeResult struct {
	MergedFiles []string
	Conflicts   []string
	DiffStat    string
}

// WorkspaceIntegrator is an optional extension implemented by Workspaces
// adapters that can inspect and 3-way merge managed child worktrees.
type WorkspaceIntegrator interface {
	SummarizeWorktree(context.Context, domain.Thread) (WorktreeSummary, error)
	MergeWorktree(context.Context, string, domain.Thread) (WorktreeMergeResult, error)
}

var ErrWorkspaceBusy = errors.New("workspace in use by another operation")

func (s *Service) planWorkspace(t *domain.Thread, c Submit) error {
	if !c.Worktree && !c.Scratch && !c.Checkpoints {
		return nil
	}
	if s.Workspaces == nil || !domain.ValidProject(s.Home) {
		return errors.New("workspace support is unavailable")
	}
	w := t.Workspace
	w.Checkpoints = w.Checkpoints || c.Checkpoints
	switch {
	case c.Scratch:
		w.Scratch = true
		w.Directory = filepath.Join(s.Home, "scratch", s.Now().UTC().Format("2006-01-02")+"-"+c.Key)
		t.Project = w.Directory
	case c.Worktree:
		w.Directory = filepath.Join(s.Home, "worktrees", c.Key)
		w.Branch = c.Branch
		if w.Branch == "" {
			w.Branch = "hive/" + c.Key
		}
		if c.CopyOf == "" && w.Branch == CopyBranch(c.Key) {
			return errors.New("this branch name is reserved for review copies") // prune would delete the work
		}
		w.Base = c.Base
		if w.Base == "" {
			w.Base = "HEAD"
		}
	}
	t.Workspace = w
	return nil
}

// All Git I/O is outside journal transactions, but inside the thread and
// directory leases. A failed post-run snapshot must never replay the turn.
func (s *Service) runInWorkspace(ctx context.Context, d *dispatch, c Submit, h agent.Hooks, turn *domain.Turn, goals *goalRun) (agent.Result, error) {
	t := d.before
	create := c.Thread == "" && (c.Parent == "" || c.Worktree)
	captures := t.Workspace.Captures() && c.CopyOf == ""
	if c.CopyOf != "" {
		copier, canCopy := s.Workspaces.(WorkspaceCopier)
		remover, canRemove := s.Workspaces.(WorkspaceRemover)
		if !canCopy || !canRemove {
			return agent.Result{}, errors.New("workspace support is unavailable")
		}
		if err := copier.Copy(ctx, c.CopyOf, t); err != nil {
			return agent.Result{}, err
		}
		defer func() {
			clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			defer cancel()
			_ = remover.Remove(clean, t)
		}()
	} else if s.Workspaces != nil {
		if err := s.Workspaces.Prepare(ctx, t, create); err != nil {
			return agent.Result{}, err
		}
	} else if t.Workspace != (domain.Workspace{}) {
		return agent.Result{}, errors.New("workspace support is unavailable")
	}
	if captures {
		before, err := s.Workspaces.Capture(ctx, t, turn.Key, "before")
		if err != nil {
			return agent.Result{}, err
		}
		turn.Before = before
		if err := s.Tx.RunWritable(ctx, func(w tx.WritableTx) error {
			return s.Conversation.SaveTurn(ctx, w, *turn)
		}); err != nil {
			return agent.Result{}, err
		}
	}
	if err := ctx.Err(); err != nil {
		return agent.Result{}, err
	}
	// ForTurn checks each answer again after the gate has shown the held output.
	h = serializeHooks(h)
	// A manual goal skips only the opening prompt. Steering can still prompt a proposal.
	if c.InitialGoal == "" {
		goals.startOpening(ctx, h)
	} else {
		goals.markOpeningDone()
	}
	result, err := s.invoke(ctx, d, h, turn, goals)
	// A stop during the steps below cannot interrupt a finished run.
	if stopped := ctx.Err(); stopped != nil {
		err = stopped
	}
	goals.markRunDone()
	if captures {
		save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		after, captureErr := s.Workspaces.Capture(save, t, d.outcome.Turn.Key, "after")
		goals.mu.Lock()
		if captureErr != nil {
			turn.CaptureError = captureErr.Error()
		} else {
			turn.After = after
		}
		goals.mu.Unlock()
		// Automatically clean up disposable child worktrees that produced zero
		// file or commit changes (e.g. quota-denied, failed, or read-only runs).
		if d.origin.Key != "" && create && t.Workspace.Branch != "" && captureErr == nil &&
			turn.Before.Head != "" && turn.Before == after {
			// The snapshots leave out new and staged files, so equal ones do not
			// prove that nothing is lost.
			if remover, ok := s.Workspaces.(WorkspaceRemover); ok {
				if untouched, err := remover.Untouched(save, t); err == nil && untouched {
					_ = remover.Remove(save, t)
				}
			}
		}
	}
	return result, err
}

// fromStart sets the base of a child to the commit that its worktree started
// from. The base can be the branch of the parent, which may have moved on. A
// merge would then undo the newer commits of the parent.
func fromStart(t domain.Thread, turns []domain.Turn) domain.Thread {
	if len(turns) > 0 && turns[0].Before.Head != "" {
		t.Workspace.Base = turns[0].Before.Head
	}
	return t
}

func (s *Service) Inspect(ctx context.Context, id, key string, q domain.Inspection) (string, error) {
	if s.Workspaces == nil {
		return "", errors.New("workspace support is unavailable")
	}
	var thread domain.Thread
	var turn domain.Turn
	err := s.Tx.RunReadOnly(ctx, func(r tx.ReadOnlyTx) error {
		var err error
		var ok bool
		thread, ok, err = s.Threads.Thread(ctx, r, id)
		if err != nil {
			return err
		}
		if !ok {
			return domain.ErrMissing
		}
		if q.Source == "turn" {
			turn, ok, err = s.Conversation.Turn(ctx, r, key)
			if err != nil {
				return err
			}
			if !ok || !turn.MatchesRequest(id, key) || turn.At.Project != thread.Project || turn.At.Directory != thread.Workspace.Directory {
				return domain.ErrMissing
			}
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return s.Workspaces.Inspect(ctx, thread, q, turn)
}

// Moving never rewrites the old path or moves any files. Start a new
// context so an old native session cannot be resumed in another project.
func (s *Service) Move(ctx context.Context, id, dir string) error {
	if !domain.ValidProject(dir) {
		return errors.New("invalid project directory")
	}
	return s.editIdle(ctx, id, func(t *domain.Thread) error {
		if t.Project == dir && t.Workspace == (domain.Workspace{}) {
			return nil
		}
		t.Project = dir
		t.Workspace = domain.Workspace{}
		t.Permission = ""
		t.LimitedBy = ""
		t.Head = 0
		t.Prefix = ""
		t.CompactedThrough = ""
		t.CompactionSummary = ""
		t.DropGoal()
		t.Epoch++
		return nil
	})
}
