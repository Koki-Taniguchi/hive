package usecase_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/catalog"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/queue"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestEnqueueChecksInputBeforeTouchingStorage(t *testing.T) {
	s := &usecase.Service{}
	invalid := follow("invalid")
	invalid.Text = " "
	if _, err := s.Enqueue(t.Context(), invalid, "S"); err == nil {
		t.Fatal("invalid prompt")
	}
	if _, err := s.Enqueue(t.Context(), first("new"), "S"); !errors.Is(err, domain.ErrMissing) {
		t.Fatal(err)
	}
}

func TestQueueRequiresPersistedThreadAndCurrentPlan(t *testing.T) {
	s := idleService(t)
	ctx := t.Context()
	if _, err := inject(s, "missingThread", 1).Enqueue(ctx, follow("id"), "S"); !errors.Is(err, domain.ErrMissing) {
		t.Fatal(err)
	}
	s.Agents = planningDriver{}
	saveThread(t, s, domain.Thread{ID: "root", Project: "/project", Target: policy.Target{Provider: "codex"}, Epoch: 1, Plan: true})
	c := follow("id")
	c.Permission = policy.Default
	if _, err := s.Enqueue(ctx, c, "S"); err == nil {
		t.Fatal("queued exit from plan mode")
	}
	if v := assertQueue(t, s, "S", false); v.Once || v.Items == nil {
		t.Fatal(v)
	}
}

func TestClearForKeepsTheContextOfAKnownRun(t *testing.T) {
	s := idleService(t)
	ctx := t.Context()
	epoch := func() uint64 {
		v, err := s.Show(ctx, "root")
		if err != nil {
			t.Fatal(err)
		}
		return v.Thread.Epoch
	}
	if _, err := s.Enqueue(ctx, follow("waiting"), "S"); err != nil {
		t.Fatal(err)
	}
	if err := s.ClearFor(ctx, "root", "waiting"); err != nil || epoch() != 1 {
		t.Fatal("queued run lost its context", err, epoch())
	}
	changeQueue(t, s, "S", "cancel", "waiting", "")
	for i, run := range []string{"new", ""} {
		if err := s.ClearFor(ctx, "root", run); err != nil || epoch() != uint64(i)+2 {
			t.Fatal(run, err, epoch())
		}
	}
	if err := inject(s, "receipt", 1).ClearFor(ctx, "root", "new"); !errors.Is(err, errStorage) || epoch() != 3 {
		t.Fatal(err, epoch())
	}
}

// interleavedTx lets something else happen after the first read.
type interleavedTx struct {
	tx.Runner
	then func()
}

func (r *interleavedTx) RunReadOnly(ctx context.Context, fn func(tx.ReadOnlyTx) error) error {
	err := r.Runner.RunReadOnly(ctx, fn)
	if then := r.then; then != nil {
		r.then = nil
		then()
	}
	return err
}

func TestClearForSeesARunThatEndsMeanwhile(t *testing.T) {
	s := open(t, newStore(t), func(context.Context, agent.Request, agent.Hooks) (agent.Result, error) {
		return agent.Result{Text: "done"}, nil
	})
	send(t, s, first("root"))
	between := *s
	between.Tx = &interleavedTx{Runner: s.Tx, then: func() { send(t, s, follow("run")) }}
	if err := between.ClearFor(t.Context(), "root", "run"); err != nil {
		t.Fatal(err)
	}
	if v, err := s.Show(t.Context(), "root"); err != nil || v.Thread.Epoch != 1 || v.Thread.Head != 2 {
		t.Fatal(v.Thread, err)
	}
}

func TestQueueNotificationDistinguishesSingleAndContinuousDispatch(t *testing.T) {
	s := idleService(t)
	ctx := t.Context()
	enqueue := func(id string, replay, paused bool) {
		t.Helper()
		got, err := s.Enqueue(ctx, follow(id), "S")
		if err != nil || got.Replayed != replay || got.Paused != paused || !got.Waiting {
			t.Fatal(id, got, err)
		}
	}
	enqueue("first", false, false)
	enqueue("second", false, false)
	if v := assertQueue(t, s, "S", false, "first", "second"); v.Once {
		t.Fatal(v)
	}
	changeQueue(t, s, "S", "pause", "", "")
	changeQueue(t, s, "S", "now", "second", "")
	enqueue("second", true, false)
	enqueue("first", true, true)
	enqueue("third", false, true)
	if v := assertQueue(t, s, "S", false, "second", "first", "third"); !v.Once {
		t.Fatal(v)
	}
	if v := assertQueue(t, s, "other", true, "second", "first", "third"); v.Once {
		t.Fatal(v)
	}
}

func TestEnqueueChangesTimestampOnlyWhenWakingTheThread(t *testing.T) {
	s := idleService(t)
	ctx := t.Context()
	if _, err := inject(s, "saveThread", 1).Enqueue(ctx, follow("first"), "S"); err != nil {
		t.Fatal("rewrote active thread", err)
	}
	th := assertContext(t, s, "root")
	if !th.Updated.IsZero() {
		t.Fatal(th)
	}
	th.Layout.Position = catalog.Position{Section: catalog.Settled, Pinned: true}
	saveThread(t, s, th)
	queueItems(t, s, "second")
	got := assertContext(t, s, "root")
	if got.Layout.Section != catalog.Active || !got.Layout.Pinned || !got.Updated.Equal(time.Unix(7, 0)) {
		t.Fatal(got)
	}
}

func TestQueueRejectsPartiallyReadOrNonMemberRequests(t *testing.T) {
	s := idleService(t)
	queueItems(t, s, "one")
	ctx := t.Context()
	changed := *s
	changed.Tx = &failedRead{Runner: s.Tx}
	if _, err := changed.RunNext(ctx, "root", "S", agent.Hooks{}); !errors.Is(err, errStorage) {
		t.Fatal(err)
	}
	noBody := inject(s, "queued", 1)
	if err := noBody.ChangeQueue(ctx, "root", "S", usecase.QueueChange{Action: "cancel", Key: "other"}); !errors.Is(err, queue.ErrMissing) {
		t.Fatal(err)
	}
	assertQueue(t, s, "S", false, "one")
}

func TestPauseOnFailureDoesNotRewriteAnAlreadyPausedQueue(t *testing.T) {
	s := interruptedStore(t, "root")
	ctx := t.Context()
	if err := s.ChangeQueue(ctx, "root", "S", usecase.QueueChange{Action: "pause"}); err != nil {
		t.Fatal(err)
	}
	if err := inject(s, "queue", 1).RecoverThread(ctx, "root"); !errors.Is(err, errStorage) {
		t.Fatal(err)
	}
	if err := inject(s, "saveQueue", 1).RecoverThread(ctx, "root"); err != nil {
		t.Fatal(err)
	}
	assertReservation(t, s, "root", false)
}

// A failed read must not cause an empty snapshot to be written back.
func TestQueueReadFailuresLeaveTheOrderIntact(t *testing.T) {
	s := idleService(t)
	queueItems(t, s, "one")
	ctx := t.Context()
	for _, method := range []string{"thread", "queue"} {
		if err := inject(s, method, 1).ChangeQueue(ctx, "root", "S", usecase.QueueChange{Action: "pause"}); !errors.Is(err, errStorage) {
			t.Fatal(method, err)
		}
		if _, err := inject(s, method, 1).RunNext(ctx, "root", "S", agent.Hooks{}); !errors.Is(err, errStorage) {
			t.Fatal(method, err)
		}
	}
	if err := s.Tx.RunWritable(ctx, func(w tx.WritableTx) error {
		return s.Queues.SaveQueue(ctx, w, "root", queue.State{Keys: []string{"orphan"}, Owner: "S"})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RunNext(ctx, "root", "S", agent.Hooks{}); !errors.Is(err, queue.ErrMissing) {
		t.Fatal(err)
	}
}
