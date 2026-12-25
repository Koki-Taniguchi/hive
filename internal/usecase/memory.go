package usecase

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/memory"
)

func (s *Service) Notes(ctx context.Context, project string) (domain.Memory, error) {
	return s.ReadNotes(ctx, project, "", "")
}

func (s *Service) ReadNotes(ctx context.Context, project, name, query string) (domain.Memory, error) {
	if !domain.ValidMemoryScope(project) {
		return domain.Memory{}, errors.New("invalid memory scope")
	}
	var m domain.Memory
	err := s.Tx.RunReadOnly(ctx, func(t tx.ReadOnlyTx) error {
		var err error
		m, err = s.Memories.Memory(ctx, t, project)
		return err
	})
	if err != nil {
		return domain.Memory{}, err
	}
	return m.Select(name, query)
}

func (s *Service) EditNote(ctx context.Context, project, name string, text *string) error {
	return s.ChangeNote(ctx, project, name, text, nil, false)
}

// ChangeNote is for explicit user edits only. A tool must derive its
// identity and project from an active execution in the same transaction.
func (s *Service) ChangeNote(ctx context.Context, project, name string, text *string, expected *uint64, undo bool) error {
	if !domain.ValidMemoryScope(project) {
		return errors.New("invalid memory scope")
	}
	return s.Tx.RunWritable(ctx, func(w tx.WritableTx) error {
		return s.recordNote(ctx, w, project, name, text, expected, undo, domain.Author{})
	})
}

// SetAutomatic grants the agent project-only access until revoked. Re-enabling
// it starts a new generation rather than reactivating old tool sessions.
func (s *Service) SetAutomatic(ctx context.Context, project string, on bool) error {
	if !domain.ValidProject(project) {
		return errors.New("automatic memory requires a project")
	}
	return s.Tx.RunWritable(ctx, func(w tx.WritableTx) error {
		m, err := s.Memories.Memory(ctx, w, project)
		if err != nil {
			return err
		}
		if on && m.AutoSince != 0 && !m.AutoDisabled {
			return nil
		}
		if !on && m.AutoSince == 0 && m.AutoDisabled {
			return nil
		}
		m.Revision++
		m.AutoSince = 0
		m.AutoDisabled = !on
		if on {
			m.AutoSince = m.Revision
		}
		return s.Memories.SaveMemory(ctx, w, m)
	})
}

func (s *Service) recordNote(ctx context.Context, w tx.WritableTx, project, name string, text *string, expected *uint64, undo bool, by domain.Author) error {
	_, err := s.recordMemory(ctx, w, project, expected, func(m domain.Memory, now time.Time) (domain.Memory, error) {
		by.At = now
		return m.Change(name, text, by, undo)
	})
	return err
}

func (s *Service) recordMemoryWrite(ctx context.Context, w tx.WritableTx, project, name, text string, replaces []string, expected *uint64, by domain.Author) (domain.Memory, error) {
	next, err := s.recordMemory(ctx, w, project, expected, func(m domain.Memory, now time.Time) (domain.Memory, error) {
		by.At = now
		return m.Consolidate(name, text, replaces, by)
	})
	if errors.Is(err, domain.ErrProtectedNote) {
		return domain.Memory{}, fmt.Errorf("%w: %w", ErrToolDenied, err)
	}
	return next, err
}

func (s *Service) recordMemory(ctx context.Context, w tx.WritableTx, project string, expected *uint64, edit func(domain.Memory, time.Time) (domain.Memory, error)) (domain.Memory, error) {
	m, err := s.Memories.Memory(ctx, w, project)
	if err != nil {
		return domain.Memory{}, err
	}
	if expected != nil && *expected != m.Revision {
		return domain.Memory{}, domain.ErrMemoryChanged
	}
	next, err := edit(m, s.Now().UTC())
	if err != nil {
		return domain.Memory{}, err
	}
	if err := s.Memories.SaveMemory(ctx, w, next); err != nil {
		return domain.Memory{}, err
	}
	return next, nil
}

// Consolidate only against the exact project version the turn saw. An agent
// edit, another session, undo, or a revoke/re-enable always wins. Invalid or
// full notes must not discard a successful response. Storage errors roll the
// whole transaction back with the same semantics as saving the reply.
func (s *Service) rememberPreference(ctx context.Context, w tx.WritableTx, t domain.Thread, turn *domain.Turn) error {
	access := turn.At.Tools
	if !access.Write || access.AutoSince == 0 || t.Workspace.Scratch || turn.Status != domain.Completed || turn.RanShell {
		return nil
	}
	c, ok := memory.Extract(turn.Prompt)
	if !ok {
		return nil
	}
	m, err := s.Memories.Memory(ctx, w, t.Project)
	if err != nil {
		return err
	}
	if m.AutoSince != access.AutoSince || m.Revision != turn.At.Memory || !c.Novel(m.Notes) {
		return nil
	}
	by := domain.Author{FromPrompt: true, Provider: turn.At.Target.Provider, Thread: t.ID, Run: turn.Key, At: turn.Ended}
	next, err := m.Change(c.Name, &c.Text, by, false)
	if err != nil {
		turn.MemorySkipped = true
		return nil
	}
	turn.MemoryNote = c.Name
	return s.Memories.SaveMemory(ctx, w, next)
}
