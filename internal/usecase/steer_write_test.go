package usecase

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/repository"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
)

type steerHandle struct {
	tx.Writable
	sequence int
}

// Keep the actual turn values passed to the repository. A JSON round trip
// would hide aliasing between the pending and final writes.
type steerWrites struct {
	tx.Runner
	repository.Conversation
	active  *steerHandle
	saved   []domain.Turn
	failAt  int
	failure error
}

func (w *steerWrites) RunWritable(ctx context.Context, f func(tx.WritableTx) error) error {
	if w.active != nil {
		return errors.New("nested transaction")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	w.active = &steerHandle{sequence: len(w.saved) + 1}
	defer func() { w.active = nil }()
	if err := f(w.active); err != nil {
		return err
	}
	if len(w.saved) == w.failAt {
		return w.failure
	}
	return ctx.Err()
}

func (w *steerWrites) SaveTurn(ctx context.Context, handle tx.WritableTx, turn domain.Turn) error {
	if w.active == nil || handle != w.active {
		return errors.New("outside write transaction")
	}
	if w.active.sequence == 2 {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) != 10*time.Second {
			return errors.New("result commit must have an independent ten-second deadline")
		}
	}
	w.saved = append(w.saved, turn)
	return ctx.Err()
}

// noRuns knows no run by its key.
type noRuns struct {
	repository.Receipts
	repository.Queues
}

func (noRuns) Receipt(context.Context, tx.ReadOnlyTx, string) (domain.Receipt, bool, error) {
	return domain.Receipt{}, false, nil
}

func (noRuns) Queued(context.Context, tx.ReadOnlyTx, string) (domain.Submission, bool, error) {
	return domain.Submission{}, false, nil
}

func TestSteerWriteBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		failAt, writes, calls int
		want                  agent.Delivery
	}{
		{"pending_commit_fails", 1, 1, 0, ""},
		{"result_commit_fails", 2, 2, 1, agent.Unknown},
		{"client_disconnects", 0, 2, 1, agent.Queued},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				cause := errors.New("commit failed")
				db := &steerWrites{failAt: tc.failAt, failure: cause}
				s := Service{Tx: db, Conversation: db, Receipts: noRuns{}, Queues: noRuns{}, Now: time.Now}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				turn := domain.Turn{Key: "run", Status: domain.Running}
				calls := 0
				send := func(c context.Context, key, text string) (agent.Delivery, error) {
					calls++
					if c != ctx || key != "id" || text != "extra" || db.active != nil || len(db.saved) != 1 ||
						len(turn.Steers) != 0 || db.saved[0].Steers[0].Delivery != agent.Pending {
						t.Fatal("dispatch must follow the pending commit and run outside a transaction")
					}
					cancel() // The acknowledgement still needs a bounded, independent commit.
					return agent.Queued, nil
				}
				got, err := s.steer(ctx, &turn, "id", "extra", send)
				if got != tc.want || tc.failAt != 0 && !errors.Is(err, cause) || tc.failAt == 0 && err != nil ||
					calls != tc.calls || len(db.saved) != tc.writes || db.active != nil {
					t.Fatal(got, err, calls, db.saved)
				}
				if db.saved[0].Steers[0].Delivery != agent.Pending {
					t.Fatal(db.saved[0])
				}
				if tc.failAt == 1 {
					if len(turn.Steers) != 0 {
						t.Fatal(turn)
					}
					return
				}
				if db.saved[1].Steers[0].Delivery != agent.Queued || len(turn.Steers) != 1 ||
					turn.Steers[0].Delivery != tc.want {
					t.Fatal(db.saved, turn)
				}
				got, err = s.steer(t.Context(), &turn, "id", "extra", send)
				if got != tc.want || err != nil || calls != 1 || len(db.saved) != 2 {
					t.Fatal("retry issued another write", got, err, calls, db.saved)
				}
			})
		})
	}
}
