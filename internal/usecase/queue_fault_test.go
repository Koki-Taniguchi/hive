package usecase_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/queue"
	"github.com/Koki-Taniguchi/hive/internal/teststore"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

type incompleteQueue struct {
	teststore.DB
	lookups int
}

func (f *incompleteQueue) Queued(ctx context.Context, r tx.ReadOnlyTx, key string) (domain.Submission, bool, error) {
	f.lookups++
	return f.DB.Queued(ctx, r, key)
}

func (f *incompleteQueue) Queue(ctx context.Context, r tx.ReadOnlyTx, id string) (queue.State, error) {
	state, err := f.DB.Queue(ctx, r, id)
	if err != nil {
		return state, err
	}
	return state, errStorage
}

func TestQueueDoesNotActOnRowsReturnedWithAnError(t *testing.T) {
	s := idleService(t)
	queueItems(t, s, "one")
	worker := *s
	broken := &incompleteQueue{DB: s.Tx.(teststore.DB)}
	worker.Queues = broken
	ctx := t.Context()
	if err := worker.ChangeQueue(ctx, "root", "S", usecase.QueueChange{Action: "resume"}); !errors.Is(err, errStorage) {
		t.Fatal(err)
	}
	if _, err := worker.RunNext(ctx, "root", "S", agent.Hooks{}); !errors.Is(err, errStorage) || broken.lookups != 0 {
		t.Fatal(err, broken.lookups)
	}
	assertQueue(t, s, "S", false, "one")
}

func TestRecoveryDoesNotRetireAReservationAfterPartialQueueRead(t *testing.T) {
	ctx := t.Context()
	abandoned := interruptedStore(t, "root")
	recovery := *abandoned
	recovery.Queues = &incompleteQueue{DB: abandoned.Tx.(teststore.DB)}
	if err := recovery.RecoverThread(ctx, "root"); !errors.Is(err, errStorage) {
		t.Fatal(err)
	}
	assertReservation(t, abandoned, "root", true)
}

func (f *faultStore) Queue(ctx context.Context, r tx.ReadOnlyTx, id string) (queue.State, error) {
	if f.fail("queue") {
		return queue.State{}, errStorage
	}
	if f.fail("full") {
		return queue.State{Keys: make([]string, queue.Limit)}, nil
	}
	return f.DB.Queue(ctx, r, id)
}

func (f *faultStore) Queued(ctx context.Context, r tx.ReadOnlyTx, key string) (domain.Submission, bool, error) {
	if f.fail("queued") {
		return domain.Submission{}, false, errStorage
	}
	if f.fail("lost-item") {
		return domain.Submission{}, false, nil
	}
	return f.DB.Queued(ctx, r, key)
}

func (f *faultStore) SaveQueue(ctx context.Context, w tx.WritableTx, id string, state queue.State) error {
	if f.fail("saveQueue") {
		return errStorage
	}
	return f.DB.SaveQueue(ctx, w, id, state)
}

func (f *faultStore) SaveQueued(ctx context.Context, w tx.WritableTx, input domain.Submission) error {
	if f.fail("saveQueued") {
		return errStorage
	}
	return f.DB.SaveQueued(ctx, w, input)
}

func (f *faultStore) RemoveQueued(ctx context.Context, w tx.WritableTx, e domain.Effect) error {
	if f.fail("removeQueued") {
		return errStorage
	}
	return f.DB.RemoveQueued(ctx, w, e)
}

func TestQueueFaultsBeforeDispatch(t *testing.T) {
	ctx := t.Context()
	calls := 0
	s := open(t, newStore(t), func(context.Context, agent.Request, agent.Hooks) (agent.Result, error) {
		calls++
		return agent.Result{Session: "finished"}, nil
	})
	send(t, s, first("root"))
	for _, method := range []string{"receipt", "thread", "queue", "queued", "saveQueued", "saveQueue"} {
		if _, err := inject(s, method, 1).Enqueue(ctx, follow("a"), "S"); !errors.Is(err, errStorage) {
			t.Fatal(method, err)
		}
		assertQueue(t, s, "S", false)
	}
	if _, err := inject(s, "full", 1).Enqueue(ctx, follow("a"), "S"); err != queue.ErrFull {
		t.Fatal(err)
	}
	if _, err := inject(s, "queue", 1).Send(ctx, follow("a"), agent.Hooks{}); !errors.Is(err, errStorage) {
		t.Fatal(err)
	}
	queueItems(t, s, "a", "b")
	if v, err := s.Status(ctx, "root", "new"); err != nil || v.Waiting != 2 || !v.Paused || v.Once {
		t.Fatal(v, err)
	}
	if _, err := s.Status(ctx, "missing", "S"); err != domain.ErrMissing {
		t.Fatal(err)
	}
	for _, method := range []string{"thread", "queue"} {
		if _, err := inject(s, method, 1).Status(ctx, "root", "S"); !errors.Is(err, errStorage) {
			t.Fatal(method, err)
		}
	}
	for _, method := range []string{"thread", "queue", "queued", "lost-item"} {
		if _, err := inject(s, method, 1).Queue(ctx, "root", "S"); err == nil {
			t.Fatal(method)
		}
	}
	for _, method := range []string{"queued", "removeQueued", "saveQueue", "insert"} {
		fault := inject(s, method, 1)
		if err := fault.ChangeQueue(ctx, "root", "S", usecase.QueueChange{Action: "cancel", Key: "a"}); !errors.Is(err, errStorage) {
			t.Fatal(method, err)
		}
		assertQueue(t, s, "S", false, "a", "b")
	}
	for _, tc := range []struct {
		method string
		at     int
	}{
		{"thread", 1}, {"queue", 1}, {"queued", 1}, {"queue", 2}, {"queued", 2},
		{"removeQueued", 1}, {"saveQueue", 1}, {"saveThread", 1}, {"saveTurn", 1}, {"insert", 1},
	} {
		fault := inject(s, tc.method, tc.at)
		if _, err := fault.RunNext(ctx, "root", "S", agent.Hooks{}); !errors.Is(err, errStorage) || calls != 1 {
			t.Fatal(tc, err, calls)
		}
		assertQueue(t, s, "S", false, "a", "b")
	}
	failed := *s
	failed.Outbox = brokenOutbox{s.Outbox}
	if _, err := failed.RunNext(ctx, "root", "S", agent.Hooks{}); !errors.Is(err, errStorage) || calls != 1 {
		t.Fatal(err, calls)
	}
	assertQueue(t, s, "S", false, "a", "b")
	runNext(t, s, "S", "a")
}

func TestQueueStopsOnFailureAndRecovery(t *testing.T) {
	for _, mode := range []string{"failed", "canceled", "lost", "pause-fault"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls := 0
			s := open(t, newStore(t), func(_ context.Context, r agent.Request, _ agent.Hooks) (agent.Result, error) {
				calls++
				if r.Key == "a" {
					switch mode {
					case "canceled":
						cancel() // Even a provider ignoring cancellation must not drain the rest.
					case "failed", "pause-fault":
						return agent.Result{}, fmt.Errorf("provider unavailable")
					}
				}
				return agent.Result{Session: "live"}, nil
			})
			send(t, s, first("root"))
			queueItems(t, s, "a", "b", "c")
			run := s
			if mode == "lost" {
				run = inject(s, "saveTurn", 2)
			}
			if mode == "pause-fault" {
				run = inject(s, "saveQueue", 2)
			}
			out, err := run.RunNext(ctx, "root", "S", agent.Hooks{})
			switch mode {
			case "lost", "pause-fault":
				if !errors.Is(err, errStorage) {
					t.Fatal(err)
				}
				if err := s.Recover(t.Context()); err != nil {
					t.Fatal(err)
				}
				out = send(t, s, follow("a"))
				if !out.Replayed || out.Turn.Status != domain.Interrupted {
					t.Fatal(out)
				}
			case "failed":
				if err != nil || out.Turn.Status != domain.Failed {
					t.Fatal(out, err)
				}
			case "canceled":
				if err != nil || out.Turn.Status != domain.Interrupted {
					t.Fatal(out, err)
				}
			}
			assertQueue(t, s, "S", true, "b", "c")
			runNext(t, s, "S", "")
			if calls != 2 {
				t.Fatal("reissued after failure", calls)
			}
			changeQueue(t, s, "S", "resume", "", "")
			runNext(t, s, "S", "b")
			assertQueue(t, s, "S", false, "c")
		})
	}
}
