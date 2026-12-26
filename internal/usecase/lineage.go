package usecase

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"

	"github.com/Koki-Taniguchi/hive/internal/catalog"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
)

func (s *Service) inherit(ctx context.Context, r tx.ReadOnlyTx, dst *domain.Thread, c Submit) (domain.Thread, error) {
	parent, ok, err := s.Threads.Thread(ctx, r, c.Parent)
	if err != nil {
		return parent, err
	}
	if !ok || parent.Layout.Section == catalog.Archived {
		return parent, domain.ErrMissing
	}
	if c.WorkspaceOnly {
		dst.Project, dst.Target, dst.Workspace = parent.Project, parent.Target, parent.Workspace
		return parent, nil
	}
	a, err := readAncestry(ctx, r, s.Conversation, parent)
	if err != nil {
		return parent, err
	}
	return parent, a.applyFork(dst, parent, c)
}

var errEmptyFork = errors.New("no finished turn to fork")

func (a ancestry) applyFork(dst *domain.Thread, parent domain.Thread, c Submit) error {
	if len(a.turns) == 0 {
		return errEmptyFork
	}
	last := len(a.turns) - 1
	if c.AtTurn != "" {
		if last = indexOf(a.turns, c.AtTurn); last < 0 {
			return errTurnMissing
		}
	}
	prefix, err := a.prefixAt(last)
	if err != nil {
		return err
	}
	dst.Parent, dst.Project, dst.Target = parent.ID, parent.Project, parent.Target
	dst.Prefix, dst.Plan = prefix, parent.Plan
	if i := indexOf(a.turns, parent.CompactedThrough); i >= 0 && i <= last {
		dst.CompactedThrough = parent.CompactedThrough
		dst.CompactionSummary = parent.CompactionSummary
	}
	if !c.Worktree {
		dst.Workspace = parent.Workspace
	}
	// Explicit checkpoint selection is applied once in planWorkspace.
	return nil
}

func indexOf(turns []domain.Turn, key string) int {
	for i, t := range turns {
		if t.Key == key {
			return i
		}
	}
	return -1
}

func (s *Service) Context(ctx context.Context, id string) (Timeline, error) {
	var v Timeline
	err := s.Tx.RunReadOnly(ctx, func(r tx.ReadOnlyTx) error {
		thread, ok, err := s.Threads.Thread(ctx, r, id)
		if err != nil {
			return err
		}
		if !ok {
			return domain.ErrMissing
		}
		v.Thread = s.visibleThread(thread)
		v.Turns, err = s.contextTurns(ctx, r, thread)
		return err
	})
	return v, err
}

type Rewind struct {
	Before bool `json:"before,omitempty"`
	Files  bool `json:"files,omitempty"`
}

// errTurnMissing is a domain.ErrMissing that does not blame the thread.
var errTurnMissing error = missingTurn{}

type missingTurn struct{}

func (missingTurn) Error() string        { return "turn not found" }
func (missingTurn) Is(target error) bool { return target == domain.ErrMissing }

// planRewind resolves a position in the visible history without acquiring
// locks, mutating the stored thread or touching the checkout.
func (a ancestry) planRewind(t domain.Thread, key string, opts Rewind, home string) (domain.Thread, domain.Snapshot, error) {
	i := indexOf(a.turns, key)
	if i < 0 {
		return domain.Thread{}, domain.Snapshot{}, errTurnMissing
	}
	snap := a.turns[i].After
	if opts.Before {
		snap = a.turns[i].Before
		i--
	}
	t.Prefix = ""
	if i >= 0 {
		prefix, err := a.prefixAt(i)
		if err != nil {
			return domain.Thread{}, domain.Snapshot{}, err
		}
		t.Prefix = prefix
	}
	t.Permission, t.CompactedThrough, t.CompactionSummary, t.LimitedBy = "", "", "", ""
	t.DropGoal()
	t.Head = 0
	t.Epoch++
	if opts.Files {
		if t.Workspace.Branch == "" || snap.Tree == "" || snap.Head == "" || !domain.ValidProject(home) {
			return domain.Thread{}, domain.Snapshot{}, errors.New("file rewind needs a managed worktree and a complete checkpoint")
		}
		suffix := t.ID + "-rewind-" + strconv.FormatUint(t.Epoch, 10)
		t.Workspace.Directory = filepath.Join(home, "worktrees", suffix)
		t.Workspace.Branch = "hive/" + suffix
		t.Workspace.Base = snap.Head
	}
	return t, snap, nil
}

func (s *Service) canRestore(ctx context.Context, r tx.ReadOnlyTx, t domain.Thread) error {
	if t.Active != "" {
		return domain.ErrBusy
	}
	if t.Layout.Section == catalog.Archived {
		return catalog.ErrArchived
	}
	return s.requireEmptyQueue(ctx, r, t.ID)
}

func (s *Service) exclusiveCheckout(ctx context.Context, r tx.ReadOnlyTx, t domain.Thread) error {
	threads, err := s.Threads.Threads(ctx, r)
	if err != nil {
		return err
	}
	for _, other := range threads {
		if other.ID != t.ID && other.Dir() == t.Dir() {
			return ErrWorkspaceBusy
		}
	}
	return nil
}

// Rewind creates a new epoch. Restoring files materializes a NEW worktree
// first, without discarding any user file, index, branch, or native session.
func (s *Service) Rewind(ctx context.Context, id, key string, opts Rewind) error {
	if !domain.ValidKey(id) {
		return domain.ErrMissing
	}
	if !domain.ValidKey(key) {
		return errTurnMissing
	}
	unlock, held, err := s.Locks.TryThreadLock(ctx, id)
	if err != nil {
		return err
	}
	if !held {
		return domain.ErrBusy
	}
	defer unlock()
	var old, next domain.Thread
	var snap domain.Snapshot
	err = s.Tx.RunReadOnly(ctx, func(r tx.ReadOnlyTx) error {
		t, ok, err := s.Threads.Thread(ctx, r, id)
		if err != nil {
			return err
		}
		if !ok {
			return domain.ErrMissing
		}
		if err = s.canRestore(ctx, r, t); err != nil {
			return err
		}
		a, err := readAncestry(ctx, r, s.Conversation, t)
		if err != nil {
			return err
		}
		old = t
		next, snap, err = a.planRewind(t, key, opts, s.Home)
		if err != nil {
			return err
		}
		if opts.Files {
			if s.Workspaces == nil {
				return errors.New("workspace support is unavailable")
			}
			return s.exclusiveCheckout(ctx, r, t)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if opts.Files {
		free, ok, err := s.Locks.TryWorkspace(ctx, old.Dir(), true)
		if err != nil {
			return err
		}
		if !ok {
			return ErrWorkspaceBusy
		}
		defer free()
		if err := s.Workspaces.Restore(ctx, next, snap); err != nil {
			return err
		}
	}
	return s.Tx.RunWritable(ctx, func(w tx.WritableTx) error {
		t, ok, err := s.Threads.Thread(ctx, w, id)
		if err != nil {
			return err
		}
		if !ok || t != old {
			return ErrChanged
		}
		if err = s.canRestore(ctx, w, t); err != nil {
			return err
		}
		if opts.Files {
			if err = s.exclusiveCheckout(ctx, w, old); err != nil {
				return err
			}
		}
		next.Updated = s.Now().UTC()
		return s.Threads.SaveThread(ctx, w, next)
	})
}
