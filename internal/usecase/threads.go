package usecase

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"hive/internal/agent"
	"hive/internal/domain"
	"hive/internal/domain/tx"
)

// Recover retires abandoned attempts. A different hive client can own a live
// attempt, so absence of a process-local handle is not evidence of a crash.
func (s *Service) Recover(ctx context.Context) error {
	var pending []domain.Effect
	if err := s.Tx.RunReadOnly(ctx, func(r tx.ReadOnlyTx) error {
		var err error
		pending, err = s.Outbox.Pending(ctx, r)
		return err
	}); err != nil {
		return err
	}
	for _, e := range pending {
		if err := s.recoverOne(ctx, e); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) recoverOne(ctx context.Context, e domain.Effect) error {
	release, ok, err := s.Locks.TryThreadLock(ctx, e.Thread)
	if err != nil || !ok {
		return err
	}
	defer release()
	var turn domain.Turn
	if err := s.Tx.RunReadOnly(ctx, func(r tx.ReadOnlyTx) error {
		active, ok, err := s.Outbox.FindEffect(ctx, r, e.Thread)
		if err != nil || !ok || active != e {
			return err
		}
		turn, ok, err = s.Conversation.Turn(ctx, r, e.Key)
		if err != nil {
			return err
		}
		if !ok || turn.Status != domain.Running || turn.At.Thread != e.Thread {
			return domain.ErrStale
		}
		return nil
	}); err != nil {
		return err
	}
	if turn.Key == "" {
		return nil
	}
	turn.Status = domain.Interrupted
	turn.Failure = "provider process lost; external outcome unknown, not reissued"
	return s.finish(ctx, &turn)
}

func (s *Service) resolve(thread domain.Thread, provider, model string) (agent.Connection, error) {
	if provider == "" {
		provider = thread.Target.Provider
	}
	if model == "" && provider == thread.Target.Provider {
		model = thread.Target.Model
	}
	return s.Agents.Resolve(provider, model)
}

func (s *Service) Configure(ctx context.Context, id, provider, model string) error {
	if provider == "" && model == "" {
		return errors.New("specify a provider or model")
	}
	if err := validModel(model); err != nil {
		return err
	}
	return s.editIdle(ctx, id, func(t *domain.Thread) error {
		conn, err := s.resolve(*t, provider, model)
		if err != nil {
			return err
		}
		t.Target = conn.Target
		return nil
	})
}

func (s *Service) Clear(ctx context.Context, id string) error {
	return s.editIdle(ctx, id, func(t *domain.Thread) error {
		t.Head = 0
		t.Epoch++
		return nil
	})
}

func (s *Service) editIdle(ctx context.Context, id string, edit func(*domain.Thread) error) error {
	if !validKey(id) {
		return errors.New("invalid thread ID")
	}
	return s.Tx.RunWritable(ctx, func(w tx.WritableTx) error {
		t, ok, err := s.Threads.Thread(ctx, w, id)
		if err != nil {
			return err
		}
		if !ok {
			return domain.ErrMissing
		}
		if _, active, err := s.Outbox.FindEffect(ctx, w, id); err != nil {
			return err
		} else if active {
			return domain.ErrBusy
		}
		if err := edit(&t); err != nil {
			return err
		}
		t.Updated = s.Now().UTC()
		return s.Threads.SaveThread(ctx, w, t)
	})
}

func (s *Service) List(ctx context.Context) ([]domain.Thread, error) {
	var items []domain.Thread
	err := s.Tx.RunReadOnly(ctx, func(r tx.ReadOnlyTx) error {
		var err error
		items, err = s.Threads.Threads(ctx, r)
		return err
	})
	return items, err
}

type Timeline struct {
	Thread domain.Thread `json:"thread"`
	Turns  []domain.Turn `json:"turns"`
}

func (s *Service) Show(ctx context.Context, id string) (Timeline, error) {
	var v Timeline
	err := s.Tx.RunReadOnly(ctx, func(r tx.ReadOnlyTx) error {
		thread, ok, err := s.Threads.Thread(ctx, r, id)
		if err != nil {
			return err
		}
		if !ok {
			return domain.ErrMissing
		}
		v.Thread = thread
		v.Turns, err = s.Conversation.History(ctx, r, id)
		return err
	})
	return v, err
}

func (s *Service) Notes(ctx context.Context, project string) (domain.Memory, error) {
	var m domain.Memory
	err := s.Tx.RunReadOnly(ctx, func(t tx.ReadOnlyTx) error {
		var err error
		m, err = s.Memories.Memory(ctx, t, project)
		return err
	})
	return m, err
}

// EditNote is for an explicit user action, never implicit provider output.
// A nil text deletes the note from future contexts, not from previous turns.
func (s *Service) EditNote(ctx context.Context, project, name string, text *string) error {
	if !validProject(project) || strings.TrimSpace(name) == "" || len(name) > 128 || !utf8.ValidString(name) || strings.ContainsAny(name, "\n\r\x00") {
		return errors.New("invalid project or note name")
	}
	return s.Tx.RunWritable(ctx, func(w tx.WritableTx) error {
		m, err := s.Memories.Memory(ctx, w, project)
		if err != nil {
			return err
		}
		if text == nil {
			if _, ok := m.Notes[name]; !ok {
				return errors.New("note not found")
			}
			delete(m.Notes, name)
		} else {
			if strings.TrimSpace(*text) == "" || !utf8.ValidString(*text) {
				return errors.New("empty or invalid note")
			}
			if m.Notes == nil {
				m.Notes = make(map[string]string)
			}
			m.Notes[name] = *text
			total := 0
			for k, v := range m.Notes {
				total += len(k) + len(v)
			}
			if len(m.Notes) > 128 || total > 8192 {
				return errors.New("project notes exceed 128 entries or 8192 bytes")
			}
		}
		m.Revision++
		return s.Memories.SaveMemory(ctx, w, m)
	})
}
