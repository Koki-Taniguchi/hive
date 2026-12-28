package usecase

import (
	"cmp"
	"context"
	"errors"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/catalog"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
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

// RecoverThread checks just the contested thread. A failed lock acquisition
// means the owner is alive and its reservation must be left alone.
func (s *Service) RecoverThread(ctx context.Context, id string) error {
	var e domain.Effect
	var ok bool
	err := s.Tx.RunReadOnly(ctx, func(r tx.ReadOnlyTx) error {
		var err error
		e, ok, err = s.Outbox.FindEffect(ctx, r, id)
		return err
	})
	if err != nil || !ok {
		return err
	}
	return s.recoverOne(ctx, e)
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
		if !ok || turn.Status != domain.Running || !turn.MatchesRequest(e.Thread, e.Key) {
			return domain.ErrStale
		}
		return nil
	}); err != nil {
		return err
	}
	if turn.Key == "" {
		return nil
	}
	return s.abandon(ctx, &turn)
}

// abandon ends a running turn of a thread that the caller has locked. Its owner
// would still have that lock.
func (s *Service) abandon(ctx context.Context, turn *domain.Turn) error {
	turn.Status = domain.Interrupted
	turn.Failure = "provider process lost; external outcome unknown, not reissued"
	return s.finish(ctx, turn)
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
	if err := domain.ValidateModel(model); err != nil {
		return err
	}
	cfg, _ := s.settings()
	return s.editIdle(ctx, id, func(t *domain.Thread) error {
		conn, err := s.resolve(*t, provider, model)
		if err != nil {
			return err
		}
		if t.Plan && !conn.Capabilities.Plan {
			return ErrPlanUnavailable
		}
		if cfg.Choose(t.Project, conn.Target.Provider).Disabled {
			return s.disabled(conn.Target.Provider)
		}
		if err := s.mayRun(conn.Target, ""); err != nil {
			return err
		}
		if conn.Target.Provider != t.Target.Provider || conn.Target.Profile != t.Target.Profile {
			t.Permission = ""
		}
		if t.Target != conn.Target {
			t.LimitedBy = ""
		}
		t.Target = conn.Target
		return nil
	})
}

func (s *Service) Clear(ctx context.Context, id string) error { return s.ClearFor(ctx, id, "") }

// ClearFor starts a new context for the run with this key. It keeps the context
// if the run is known, because the caller then only repeats a request.
func (s *Service) ClearFor(ctx context.Context, id, run string) error {
	known := false
	check := func(r tx.ReadOnlyTx) (err error) {
		known, err = s.knownRun(ctx, r, run)
		return err
	}
	// The thread of a known run can be busy, which is no error then.
	if err := s.Tx.RunReadOnly(ctx, check); err != nil || known {
		return err
	}
	err := s.editIdleAt(ctx, id, func(r tx.ReadOnlyTx, t *domain.Thread) error {
		if err := check(r); err != nil || known {
			return cmp.Or(err, domain.ErrConflict) // rolls back
		}
		t.Permission = ""
		t.LimitedBy = ""
		t.Plan = false
		t.Head = 0
		t.Prefix = ""
		t.CompactedThrough = ""
		t.CompactionSummary = ""
		t.DropGoal()
		t.Epoch++
		return nil
	})
	if known {
		return nil
	}
	return err
}

// knownRun reports whether a run with this key has started or waits in a queue.
func (s *Service) knownRun(ctx context.Context, r tx.ReadOnlyTx, key string) (bool, error) {
	if key == "" {
		return false, nil
	}
	_, known, err := s.Receipts.Receipt(ctx, r, key)
	if err == nil && !known {
		_, known, err = s.Queues.Queued(ctx, r, key)
	}
	return known, err
}

// ErrCompactStale reports that a summary no longer covers the conversation.
var ErrCompactStale = errors.New("the conversation changed during compaction; run /compact again")

// Compact records a boundary without a generated summary.
func (s *Service) Compact(ctx context.Context, id string) (int, error) {
	return s.CompactWithSummary(ctx, id, "", "")
}

// CompactWithSummary records a compaction boundary and optional LLM-generated
// continuation summary produced by the configured compactor role. A non-empty
// through is the last turn the summary covers, which must still be the last.
func (s *Service) CompactWithSummary(ctx context.Context, id, through, summary string) (int, error) {
	summary = textPrefix(strings.TrimSpace(summary), 4000)
	var n int
	err := s.editIdleAt(ctx, id, func(r tx.ReadOnlyTx, t *domain.Thread) error {
		items, err := s.contextTurns(ctx, r, *t)
		if err != nil {
			return err
		}
		if len(items) == 0 {
			return errors.New("no conversation to compact")
		}
		if last := items[len(items)-1].Key; through != "" && through != last {
			return ErrCompactStale
		}
		n = len(items)
		t.CompactedThrough = items[n-1].Key
		t.CompactionSummary = summary
		return nil
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

func (s *Service) editIdle(ctx context.Context, id string, edit func(*domain.Thread) error) error {
	return s.editIdleAt(ctx, id, func(_ tx.ReadOnlyTx, t *domain.Thread) error { return edit(t) })
}

func (s *Service) editIdleAt(ctx context.Context, id string, edit func(tx.ReadOnlyTx, *domain.Thread) error) error {
	if !domain.ValidKey(id) {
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
		if t.Layout.Section == catalog.Archived {
			return catalog.ErrArchived
		}
		if _, active, err := s.Outbox.FindEffect(ctx, w, id); err != nil {
			return err
		} else if active {
			return domain.ErrBusy
		}
		if err := s.requireEmptyQueue(ctx, w, id); err != nil {
			return err
		}
		if err := edit(w, &t); err != nil {
			return err
		}
		t.Updated = s.Now().UTC()
		return s.Threads.SaveThread(ctx, w, t)
	})
}

func (s *Service) List(ctx context.Context) ([]domain.Thread, error) {
	return s.Find(ctx, catalog.Query{})
}

// Fetch only the exact failed attempt recorded at the conversation head.
func (s *Service) lastLimit(ctx context.Context, r tx.ReadOnlyTx, t domain.Thread) (*agent.StopLimit, error) {
	if t.LimitedBy == "" {
		return nil, nil
	}
	turn, ok, err := s.Conversation.Turn(ctx, r, t.LimitedBy)
	if err != nil {
		return nil, err
	}
	if !ok || !turn.MatchesRequest(t.ID, t.LimitedBy) || turn.At.Target != t.Target || turn.At.Epoch != t.Epoch || turn.At.Head+1 != t.Head || turn.Status != domain.Failed || turn.Reply.Usage.Limit == nil {
		return nil, domain.ErrStale
	}
	return turn.Reply.Usage.Limit, nil
}

// ThreadStatus is a lightweight snapshot for busy-input routing. It omits
// conversation and waiting prompt bodies regardless of history length.
type ThreadStatus struct {
	Limit         *agent.StopLimit `json:"limit,omitempty"`
	WaitingFor    string           `json:"waiting_for,omitempty"`
	RunningTools  int              `json:"running_tools,omitempty"`
	FinishedTools int              `json:"finished_tools,omitempty"`
	Thread        domain.Thread    `json:"thread"`
	Waiting       int              `json:"waiting"`
	Paused        bool             `json:"paused"`
	Once          bool             `json:"once,omitempty"`
	CanSteer      bool             `json:"can_steer"`
}

func (s *Service) Status(ctx context.Context, id, server string) (ThreadStatus, error) {
	var v ThreadStatus
	err := s.Tx.RunReadOnly(ctx, func(r tx.ReadOnlyTx) error {
		thread, ok, err := s.Threads.Thread(ctx, r, id)
		if err != nil {
			return err
		}
		if !ok {
			return domain.ErrMissing
		}
		state, err := s.Queues.Queue(ctx, r, id)
		if err != nil {
			return err
		}
		v.Limit, err = s.lastLimit(ctx, r, thread)
		if err != nil {
			return err
		}
		v.Thread = s.visibleThread(thread)
		v.Waiting = len(state.Keys)
		v.Paused = v.Waiting > 0 && state.Next(server) == ""
		v.Once = !v.Paused && state.Once
		return nil
	})
	return v, err
}

// ObservedTurn is a read-only view of a single execution. The caller
// never needs a provider's private continuation or the active tool grant.
func (s *Service) ObservedTurn(ctx context.Context, e domain.Effect) (domain.Turn, error) {
	var t domain.Turn
	err := s.Tx.RunReadOnly(ctx, func(r tx.ReadOnlyTx) error {
		v, ok, err := s.Conversation.Turn(ctx, r, e.Key)
		if err != nil {
			return err
		}
		if !ok || !v.MatchesRequest(e.Thread, e.Key) {
			return domain.ErrStale
		}
		t = v
		t.GrantHash, t.Reply.Session = "", ""
		return nil
	})
	return t, err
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
		v.Thread = s.visibleThread(thread)
		v.Turns, err = s.Conversation.History(ctx, r, id)
		return err
	})
	return v, err
}
