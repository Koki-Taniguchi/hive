package usecase_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/repository"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/queue"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// Seed only the state left by a stopped host. Recovery cannot depend on
// an adapter, a running CLI or the act of submitting the original prompt.
func interruptedStore(t *testing.T, ids ...string) *usecase.Service {
	t.Helper()
	ctx := t.Context()
	s := open(t, newStore(t), nil)
	s.Agents = nil
	err := s.Tx.RunWritable(ctx, func(w tx.WritableTx) error {
		for _, id := range ids {
			key := "run-" + id
			th := domain.Thread{ID: id, Active: key, Project: "/project", Epoch: 1}
			v := domain.Turn{Key: key, At: th.Anchor(policy.Target{}, 0), Status: domain.Running, GrantHash: "active-grant",
				Steers: []domain.Steer{{Key: "pending", Delivery: agent.Pending}}}
			th.Head++
			if err := s.Threads.SaveThread(ctx, w, th); err != nil {
				return err
			}
			if err := s.Conversation.SaveTurn(ctx, w, v); err != nil {
				return err
			}
			if err := s.Outbox.Reserve(ctx, w, domain.Effect{Thread: id, Key: key}); err != nil {
				return err
			}
			if err := s.Queues.SaveQueue(ctx, w, id, queue.State{Keys: []string{"next-" + id}, Owner: "owner"}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func assertReservation(t *testing.T, s *usecase.Service, id string, running bool) {
	t.Helper()
	ctx := t.Context()
	view, err := s.Show(ctx, id)
	if err != nil || len(view.Turns) != 1 {
		t.Fatal(err, view)
	}
	turn := view.Turns[0]
	if turn.Key != "run-"+id || view.Thread.Head != 1 || len(turn.Steers) != 1 {
		t.Fatal(view)
	}
	if running {
		if turn.Status != domain.Running || view.Thread.Active != turn.Key || turn.Steers[0].Delivery != agent.Pending {
			t.Fatal(view)
		}
	} else if turn.Status != domain.Interrupted || view.Thread.Active != "" || turn.GrantHash != "" || turn.Steers[0].Delivery != agent.Unknown || !strings.Contains(turn.Failure, "not reissued") {
		t.Fatal(view)
	}
	status, err := s.Status(ctx, id, "owner")
	if err != nil || status.Waiting != 1 || status.Paused == running {
		t.Fatal(status, err)
	}
	err = s.Tx.RunReadOnly(ctx, func(r tx.ReadOnlyTx) error {
		_, ok, err := s.Outbox.FindEffect(ctx, r, id)
		if ok != running {
			t.Error(id, "reserved", ok)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRecoverThreadOnlyRetiresTheRequestedAttempt(t *testing.T) {
	ctx := t.Context()
	s := interruptedStore(t, "one", "two")
	if err := inject(s, "pending", 1).RecoverThread(ctx, "two"); err != nil {
		t.Fatal(err)
	}
	assertReservation(t, s, "one", true)
	assertReservation(t, s, "two", false)
	for _, id := range []string{"two", "missing"} {
		if err := inject(s, "lock", 1).RecoverThread(ctx, id); err != nil {
			t.Fatal(id, err)
		}
	}
	assertReservation(t, s, "one", true)
}

func TestRecoverSkipsLiveOwnerAndContinuesOtherThreads(t *testing.T) {
	ctx := t.Context()
	s := interruptedStore(t, "one", "two", "three")
	free, held, err := s.Locks.TryThreadLock(ctx, "one")
	if err != nil || !held {
		t.Fatal(held, err)
	}
	defer free()
	if err := s.RecoverThread(ctx, "one"); err != nil {
		t.Fatal(err)
	}
	assertReservation(t, s, "one", true)
	if err := s.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	assertReservation(t, s, "one", true)
	assertReservation(t, s, "two", false)
	assertReservation(t, s, "three", false)
}

func TestRecoverThreadPreservesTheOriginalErrorAndReservation(t *testing.T) {
	for _, tc := range []struct {
		name string
		n    int
		want error
	}{
		{"find", 1, errStorage}, {"lock", 1, errStorage}, {"find", 2, errStorage}, {"turn", 1, errStorage}, {"missing", 1, domain.ErrStale},
		{"retire", 1, errStorage}, {"saveQueue", 1, errStorage}, {"saveTurn", 1, errStorage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := interruptedStore(t, "id")
			err := inject(s, tc.name, tc.n).RecoverThread(t.Context(), "id")
			if !errors.Is(err, tc.want) {
				t.Fatal(err)
			}
			assertReservation(t, s, "id", true)
		})
	}
}

// A concurrent client may have retired or replaced the reservation before
// recovery acquired the lease. The second lookup is authoritative.
type replacedEffect struct {
	repository.Outbox
	reads       int
	replacement string
	failure     error
}

func (r *replacedEffect) FindEffect(ctx context.Context, v tx.ReadOnlyTx, id string) (domain.Effect, bool, error) {
	r.reads++
	e, ok, err := r.Outbox.FindEffect(ctx, v, id)
	if r.reads == 2 {
		if r.failure != nil {
			return e, ok, r.failure
		}
		if r.replacement == "" {
			return e, false, err
		}
		e.Key = r.replacement
	}
	return e, ok, err
}

func TestRecoverThreadNeverActsOnAnUnconfirmedRead(t *testing.T) {
	for _, kind := range []string{"transaction", "lookup"} {
		t.Run(kind, func(t *testing.T) {
			s := interruptedStore(t, "id")
			worker := *s
			if kind == "transaction" {
				worker.Tx = &failedRead{Runner: s.Tx}
			} else {
				worker.Outbox = &replacedEffect{Outbox: s.Outbox, failure: errStorage}
			}
			if err := worker.RecoverThread(t.Context(), "id"); !errors.Is(err, errStorage) {
				t.Fatal(err)
			}
			assertReservation(t, s, "id", true)
		})
	}
}

func TestRecoverThreadRechecksAfterLock(t *testing.T) {
	for _, next := range []string{"", "new"} {
		s := interruptedStore(t, "id")
		wrapper := &replacedEffect{Outbox: s.Outbox, replacement: next}
		s.Outbox = wrapper
		s.Conversation = inject(s, "turn", 1).Conversation
		if err := s.RecoverThread(t.Context(), "id"); err != nil || wrapper.reads != 2 {
			t.Fatal(next, err, wrapper.reads)
		}
		assertReservation(t, s, "id", true)
	}
}

// An invalid or missing record must stop before a writable transaction.
// A later guard returning the same error cannot hide a broken read check.
func TestRecoveryRejectsInconsistentTurnBeforeWriting(t *testing.T) {
	for _, tc := range []struct {
		name        string
		found       bool
		thread, key string
		status      domain.Status
	}{
		{"missing", false, "id", "run-id", domain.Running},
		{"finished", true, "id", "run-id", domain.Completed},
		{"different-thread", true, "other", "run-id", domain.Running},
		{"different-request", true, "id", "another", domain.Running},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := interruptedStore(t, "id")
			s.Conversation = turnSnapshot{Conversation: s.Conversation, found: tc.found, turn: domain.Turn{Key: tc.key, Status: tc.status, At: policy.Anchor{Thread: tc.thread, Epoch: 1, Project: "/project"}}}
			s.Tx = &interleave{Runner: s.Tx, before: func() { t.Fatal("invalid turn reached commit") }}
			if err := s.RecoverThread(t.Context(), "id"); !errors.Is(err, domain.ErrStale) {
				t.Error(err)
			}
		})
	}
}

// The owner of a running turn has the lock of its thread. Whoever repeats the
// request and gets that lock knows that the owner is gone.
func TestRepeatedRequestEndsATurnWithoutOwner(t *testing.T) {
	ctx, calls := t.Context(), 0
	s := open(t, newStore(t), func(context.Context, agent.Request, agent.Hooks) (agent.Result, error) {
		calls++
		return agent.Result{Text: "finished"}, nil
	})
	if _, err := inject(s, "retire", 1).Send(ctx, first("id"), agent.Hooks{}); !errors.Is(err, errStorage) {
		t.Fatal(err)
	}
	free, held, err := s.Locks.TryThreadLock(ctx, "id")
	if err != nil || !held {
		t.Fatal(held, err)
	}
	if o := send(t, s, first("id")); !o.Replayed || o.Turn.Status != domain.Running {
		t.Fatal(o)
	}
	free()
	if _, err := inject(s, "retire", 1).Send(ctx, first("id"), agent.Hooks{}); !errors.Is(err, errStorage) {
		t.Fatal(err)
	}
	if o := send(t, s, first("id")); !o.Replayed || o.Turn.Status != domain.Interrupted || !strings.Contains(o.Turn.Failure, "not reissued") || calls != 1 {
		t.Fatal(o, calls)
	}
	if o := send(t, s, usecase.Submit{Key: "next", Thread: "id", Text: "again"}); o.Turn.Status != domain.Completed {
		t.Fatal(o)
	}
}
