// Package usecase owns transaction boundaries. Only durable identifiers and
// immutable request data cross the gap between reservation and completion.
package usecase

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"hive/internal/agent"
	"hive/internal/domain"
	"hive/internal/domain/repository"
	"hive/internal/domain/tx"
	"hive/internal/history"
	"hive/internal/policy"
)

// Resolve is a pure lookup over the profiles configured at process startup.
type Registry interface {
	Resolve(provider, model string) (agent.Connection, error)
}

type Locks interface {
	tx.Locker
	TryUseProvider(context.Context, string) (release func(), acquired bool, err error)
}

type Service struct {
	Tx           tx.Runner
	Locks        Locks
	Threads      repository.Threads
	Conversation repository.Conversation
	Sessions     repository.Sessions
	Receipts     repository.Receipts
	Outbox       repository.Outbox
	Memories     repository.Memories
	Agents       Registry
	Now          func() time.Time
}

// Submit starts a thread when Thread is empty. Its ID then equals Key.
// Retries use exactly the same request, including the original key.
type Submit struct {
	Key           string `json:"key"`
	Thread        string `json:"thread,omitempty"`
	Project       string `json:"project,omitempty"`
	Provider      string `json:"provider,omitempty"`
	Model         string `json:"model,omitempty"`
	Text          string `json:"text"`
	IncludeMemory bool   `json:"include_memory,omitempty"`
	ForceHandoff  bool   `json:"force_handoff,omitempty"`
	HistoryBudget int    `json:"history_budget,omitempty"`
}

type Outcome struct {
	Turn     domain.Turn `json:"turn"`
	Replayed bool        `json:"replayed,omitempty"`
}

func validKey(s string) bool {
	if len(s) == 0 || len(s) > 128 {
		return false
	}
	for _, c := range s {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

func validProject(path string) bool {
	return filepath.IsAbs(path) && utf8.ValidString(path) && !strings.ContainsRune(path, '\x00')
}

func (c Submit) validate() error {
	if !validKey(c.Key) || (c.Thread != "" && !validKey(c.Thread)) {
		return errors.New("invalid request or thread ID")
	}
	if c.Thread == "" && !validProject(c.Project) {
		return errors.New("an absolute project directory is required")
	}
	if c.Thread != "" && c.Project != "" {
		return errors.New("the project belongs to the thread")
	}
	if c.HistoryBudget != 0 && (c.HistoryBudget < 1024 || c.HistoryBudget > history.MaxBytes) {
		return errors.New("history budget must be 1024 to 64000")
	}
	if strings.TrimSpace(c.Text) == "" || !utf8.ValidString(c.Text) || utf8.RuneCountInString(c.Text) > 120_000 {
		return errors.New("expected 1 to 120000 characters of UTF-8 text")
	}
	return validModel(c.Model)
}

func validModel(model string) error {
	if len(model) > 256 || strings.HasPrefix(model, "-") || strings.ContainsAny(model, "\r\n\x00") || !utf8.ValidString(model) {
		return errors.New("invalid model")
	}
	return nil
}

func (c Submit) threadID() string {
	if c.Thread == "" {
		return c.Key
	}
	return c.Thread
}

func (c Submit) receipt() domain.Receipt {
	data, _ := json.Marshal(c)
	return domain.Receipt{Key: c.Key, Thread: c.threadID(), Fingerprint: fmt.Sprintf("%x", sha256.Sum256(data))}
}

// Send holds the thread lock across the call, never the database transaction.
// A failed or ambiguous commit must never cause an automatic resubmission.
func (s *Service) Send(ctx context.Context, c Submit, h agent.Hooks) (Outcome, error) {
	if err := c.validate(); err != nil {
		return Outcome{}, err
	}
	release, held, err := s.Locks.TryThreadLock(ctx, c.threadID())
	if err != nil {
		return Outcome{}, err
	}
	if held {
		defer release()
	}
	d := dispatch{receipt: c.receipt()}
	err = s.Tx.RunReadOnly(ctx, func(r tx.ReadOnlyTx) error { return s.prepare(ctx, r, c, held, &d) })
	if err != nil || d.outcome.Replayed {
		return d.outcome, err
	}
	if err := d.buildContext(c); err != nil {
		return Outcome{}, err
	}
	unlock, inUse, err := s.Locks.TryUseProvider(ctx, d.connection.Target.Provider)
	if err != nil {
		return Outcome{}, err
	}
	if !inUse {
		return Outcome{}, fmt.Errorf("%s is being upgraded", d.connection.Target.Provider)
	}
	defer unlock()
	if err := s.Tx.RunWritable(ctx, func(w tx.WritableTx) error { return s.submit(ctx, w, c, &d) }); err != nil {
		return Outcome{}, err
	}
	if d.outcome.Replayed {
		return d.outcome, nil
	}
	if h.Started != nil {
		h.Started(c.threadID(), c.Key)
		h.Started = nil
	}
	confirm := h.Confirm
	h.Confirm = func(a agent.Approval) bool {
		if confirm == nil || a.Run != c.Key || ctx.Err() != nil {
			return false
		}
		answer := confirm(a)
		return policy.AllowOnce(c.Key, a.Run, ctx.Err() == nil, answer)
	}
	reply, runErr := d.connection.Driver.Run(ctx, d.request, h)
	turn := d.outcome.Turn
	turn.Status = domain.Completed
	turn.Reply = reply
	if runErr != nil {
		turn.Status = domain.Failed
		turn.Failure = runErr.Error()
		if errors.Is(runErr, context.Canceled) || errors.Is(runErr, context.DeadlineExceeded) {
			turn.Status = domain.Interrupted
		}
	}
	// Stopping the provider cannot cancel the transaction recording that stop.
	commitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := s.finish(commitCtx, &turn); err != nil {
		return Outcome{}, fmt.Errorf("cannot confirm turn %s; inspect before retrying: %w", turn.Key, err)
	}
	return Outcome{Turn: turn}, nil
}

func (s *Service) finish(ctx context.Context, turn *domain.Turn) error {
	return s.Tx.RunWritable(ctx, func(w tx.WritableTx) error {
		id := turn.At.Thread
		thread, ok, err := s.Threads.Thread(ctx, w, id)
		if err != nil {
			return err
		}
		if !ok || thread.Epoch != turn.At.Epoch || thread.Head != turn.At.Head+1 || thread.Active != turn.Key {
			return domain.ErrStale
		}
		if err := s.Outbox.Retire(ctx, w, domain.Effect{Thread: id, Key: turn.Key}); err != nil {
			return err
		}
		turn.Ended = s.Now().UTC()
		thread.Active = ""
		thread.Updated = turn.Ended
		if err := s.Threads.SaveThread(ctx, w, thread); err != nil {
			return err
		}
		if turn.Status == domain.Completed && turn.Reply.Session != "" {
			at := thread.Anchor(thread.Target, turn.At.Memory)
			native := policy.Session{ID: turn.Reply.Session, At: at}
			usage := turn.Reply.Usage
			if usage.Capacity != nil && *usage.Capacity > 0 && *usage.Capacity <= 1<<30 {
				native.Window = int(*usage.Capacity)
				if usage.Context != nil && *usage.Context > 0 {
					native.Used = int(min(*usage.Context, *usage.Capacity))
				}
			}
			if err := s.Sessions.SaveSession(ctx, w, native); err != nil {
				return err
			}
		}
		return s.Conversation.SaveTurn(ctx, w, *turn)
	})
}
