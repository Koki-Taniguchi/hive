package usecase

import (
	"context"
	"errors"
	"slices"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/catalog"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/queue"
)

var (
	ErrWaiting      = errors.New("thread has queued requests; resume or cancel them first")
	ErrQueueChanged = errors.New("waiting request changed during preparation")
)

type QueueView struct {
	Thread string   `json:"thread"`
	Paused bool     `json:"paused"`
	Once   bool     `json:"once,omitempty"`
	Items  []Submit `json:"items"`
}

type EnqueueResult struct {
	Thread   string `json:"thread"`
	Key      string `json:"key"`
	Waiting  bool   `json:"waiting"`
	Paused   bool   `json:"paused,omitempty"`
	Replayed bool   `json:"replayed,omitempty"`
}

type QueueChange struct {
	Action string `json:"action"`
	Key    string `json:"key,omitempty"`
	Text   string `json:"text,omitempty"`
}

// Enqueue reserves a request key, but defers history, memory and session
// selection until the preceding turn has actually committed its outcome.
func (s *Service) Enqueue(ctx context.Context, c Submit, server string) (EnqueueResult, error) {
	// A waiting request is written verbatim to the append-only journal.
	// File bodies have a one-turn lifetime and must not enter that log. Shell
	// output is only saved with the turn that it starts.
	if !c.Files.Empty() || c.ShellContext != "" {
		return EnqueueResult{}, ErrAttachmentDelivery
	}
	if server == "" {
		return EnqueueResult{}, queue.ErrOwner
	}
	if err := domain.Submission(c).Validate(); err != nil {
		return EnqueueResult{}, err
	}
	if c.Thread == "" {
		return EnqueueResult{}, domain.ErrMissing
	}
	want := c.receipt()
	cfg, _ := s.settings()
	result := EnqueueResult{Thread: c.Thread, Key: c.Key}
	err := s.Tx.RunWritable(ctx, func(w tx.WritableTx) error {
		rec, done, err := s.Receipts.Receipt(ctx, w, c.Key)
		if err != nil {
			return err
		}
		if done {
			if rec != want {
				return domain.ErrConflict
			}
			result.Replayed = true
			return nil
		}
		thread, ok, err := s.Threads.Thread(ctx, w, c.Thread)
		if err != nil {
			return err
		}
		if !ok {
			return domain.ErrMissing
		}
		if thread.Layout.Section == catalog.Archived {
			return catalog.ErrArchived
		}
		conn, err := s.resolve(thread, c.Provider, c.Model)
		if err != nil {
			return err
		}
		if _, err = c.planning(thread, conn.Capabilities, true); err != nil {
			return err
		}
		if err = c.Permission.Validate(conn.Target.Provider); err != nil {
			return err
		}
		if err = s.mayRun(conn.Target, c.Permission); err != nil {
			return err
		}
		state, err := s.Queues.Queue(ctx, w, c.Thread)
		if err != nil {
			return err
		}
		prev, seen, err := s.Queues.Queued(ctx, w, c.Key)
		if err != nil {
			return err
		}
		if seen {
			if Submit(prev) != c {
				return domain.ErrConflict
			}
			result.Replayed = true
		} else {
			if cfg.Choose(thread.Project, conn.Target.Provider).Disabled {
				return s.disabled(conn.Target.Provider)
			}
			state, err = state.Add(c.Key, server)
			if err != nil {
				return err
			}
			if err := s.Queues.SaveQueued(ctx, w, domain.Submission(c)); err != nil {
				return err
			}
			if err := s.Queues.SaveQueue(ctx, w, c.Thread, state); err != nil {
				return err
			}
			if awake := thread.Layout.Wake(); thread.Layout != awake {
				thread.Layout = awake
				thread.Updated = s.Now().UTC()
				if err := s.Threads.SaveThread(ctx, w, thread); err != nil {
					return err
				}
			}
		}
		result.Waiting = true
		result.Paused = state.Next(server) == "" || state.Once && state.Keys[0] != c.Key
		return nil
	})
	return result, err
}

func (s *Service) readQueue(ctx context.Context, r tx.ReadOnlyTx, id string) (queue.State, error) {
	if _, ok, err := s.Threads.Thread(ctx, r, id); err != nil {
		return queue.State{}, err
	} else if !ok {
		return queue.State{}, domain.ErrMissing
	}
	return s.Queues.Queue(ctx, r, id)
}

func (s *Service) waiting(ctx context.Context, r tx.ReadOnlyTx, id, key string) (Submit, error) {
	item, ok, err := s.Queues.Queued(ctx, r, key)
	if err != nil {
		return Submit{}, err
	}
	if !ok || item.Thread != id || item.Key != key {
		return Submit{}, queue.ErrMissing
	}
	return Submit(item), nil
}

func (s *Service) Queue(ctx context.Context, id, server string) (QueueView, error) {
	v := QueueView{Thread: id}
	err := s.Tx.RunReadOnly(ctx, func(r tx.ReadOnlyTx) error {
		state, err := s.readQueue(ctx, r, id)
		if err != nil {
			return err
		}
		v.Paused = len(state.Keys) > 0 && state.Next(server) == ""
		v.Once = !v.Paused && state.Once
		v.Items = make([]Submit, 0, len(state.Keys))
		for _, key := range state.Keys {
			item, err := s.waiting(ctx, r, id, key)
			if err != nil {
				return err
			}
			v.Items = append(v.Items, item)
		}
		return nil
	})
	return v, err
}

func (s *Service) ChangeQueue(ctx context.Context, id, server string, c QueueChange) error {
	return s.Tx.RunWritable(ctx, func(w tx.WritableTx) error {
		state, err := s.readQueue(ctx, w, id)
		if err != nil {
			return err
		}
		switch c.Action {
		case "pause":
			state = state.Pause()
		case "resume":
			state, err = state.Resume(server)
		case "now":
			state, err = state.Now(c.Key, server)
		case "edit", "cancel":
			if !slices.Contains(state.Keys, c.Key) {
				return queue.ErrMissing
			}
			item, err := s.waiting(ctx, w, id, c.Key)
			if err != nil {
				return err
			}
			if c.Action == "edit" {
				item.Text = c.Text
				if err := domain.Submission(item).Validate(); err != nil {
					return err
				}
				return s.Queues.SaveQueued(ctx, w, domain.Submission(item))
			}
			if err := s.removeWaiting(ctx, w, state, item); err != nil {
				return err
			}
			// A lost cancel response or late retry cannot resurrect a prompt.
			rec := item.receipt()
			rec.Canceled = true
			return s.Receipts.InsertReceipt(ctx, w, rec)
		default:
			return errors.New("unknown queue action")
		}
		if err != nil {
			return err
		}
		return s.Queues.SaveQueue(ctx, w, id, state)
	})
}

// RunNext does at most one attempt. A zero Outcome with no error means idle.
// It shares Send's locks, transaction boundaries and idempotency checks.
func (s *Service) RunNext(ctx context.Context, id, server string, h agent.Hooks) (Outcome, error) {
	var next Submit
	err := s.Tx.RunReadOnly(ctx, func(r tx.ReadOnlyTx) error {
		state, err := s.readQueue(ctx, r, id)
		if err != nil {
			return err
		}
		if key := state.Next(server); key != "" {
			next, err = s.waiting(ctx, r, id, key)
		}
		return err
	})
	if err != nil || next.Key == "" {
		return Outcome{}, err
	}
	out, err := s.send(ctx, next, h, server, domain.Effect{})
	// A concurrent cancellation retires the request ID. Only a pre-dispatch
	// conflict is safe to re-evaluate against the new head.
	if err == domain.ErrConflict {
		return Outcome{}, ErrQueueChanged
	}
	return out, err
}

func (s *Service) requireEmptyQueue(ctx context.Context, r tx.ReadOnlyTx, id string) error {
	state, err := s.Queues.Queue(ctx, r, id)
	if err != nil {
		return err
	}
	if len(state.Keys) != 0 {
		return ErrWaiting
	}
	return nil
}

// Re-read the order and the full payload under the admission transaction.
// If another client edited, canceled, paused or promoted a request while we
// built context, no provider receives the stale input.
func (s *Service) claim(ctx context.Context, w tx.WritableTx, c Submit, server string) error {
	if server == "" {
		return s.requireEmptyQueue(ctx, w, c.ThreadID())
	}
	state, err := s.Queues.Queue(ctx, w, c.Thread)
	if err != nil {
		return err
	}
	if state.Next(server) != c.Key {
		return ErrQueueChanged
	}
	current, err := s.waiting(ctx, w, c.Thread, c.Key)
	if err != nil {
		return err
	}
	if current != c {
		return ErrQueueChanged
	}
	return s.removeWaiting(ctx, w, state, c)
}

func (s *Service) removeWaiting(ctx context.Context, w tx.WritableTx, state queue.State, c Submit) error {
	next, err := state.Remove(c.Key)
	if err != nil {
		return err
	}
	if err := s.Queues.RemoveQueued(ctx, w, domain.Effect{Thread: c.Thread, Key: c.Key}); err != nil {
		return err
	}
	return s.Queues.SaveQueue(ctx, w, c.Thread, next)
}

func (s *Service) pauseWaiting(ctx context.Context, w tx.WritableTx, id string) error {
	state, err := s.Queues.Queue(ctx, w, id)
	if err != nil || state.Owner == "" {
		return err
	}
	return s.Queues.SaveQueue(ctx, w, id, state.Pause())
}
