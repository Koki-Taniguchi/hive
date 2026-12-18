package host

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// Scheduling tests use a scripted queue and a virtual clock. No journal,
// agent, polling loop or wall-clock sleep is required.
type scriptedQueue struct {
	Queues
	enqueue                           usecase.EnqueueResult
	enqueueErr, changeErr, recoverErr error
	next                              func(context.Context, int) (domain.Status, error)
	missingKey                        bool
	runs, recoveries                  []string
	changes                           []usecase.QueueChange
}

func (q *scriptedQueue) Enqueue(context.Context, usecase.Submit, string) (usecase.EnqueueResult, error) {
	return q.enqueue, q.enqueueErr
}
func (q *scriptedQueue) RunNext(ctx context.Context, id, owner string, _ agent.Hooks) (usecase.Outcome, error) {
	q.runs = append(q.runs, id)
	// No script in this suite may dispatch more than two entries. A
	// spurious third call is a failure, not another empty queue.
	if len(q.runs) > 2 {
		return usecase.Outcome{}, domain.ErrStale
	}
	if q.next == nil {
		return usecase.Outcome{}, nil
	}
	status, err := q.next(ctx, len(q.runs))
	turn := domain.Turn{Status: status}
	if status != "" && !q.missingKey {
		turn.Key = "request"
	}
	return usecase.Outcome{Turn: turn}, err
}
func (q *scriptedQueue) RecoverThread(_ context.Context, id string) error {
	q.recoveries = append(q.recoveries, id)
	return q.recoverErr
}
func (q *scriptedQueue) ChangeQueue(_ context.Context, thread, owner string, change usecase.QueueChange) error {
	q.changes = append(q.changes, change)
	return q.changeErr
}

// Broken worker paths can wait for an event that will never arrive. A
// virtual deadline fails the individual case without delaying other tests.
func workerTest(t *testing.T, test func(*testing.T, context.Context)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		test(t, ctx)
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			t.Fatal("worker failed to finish before its deadline")
		}
	})
}

func TestEnqueueWakesOnlyCommittedRunnableWork(t *testing.T) {
	for _, tc := range []struct {
		name            string
		waiting, paused bool
		err             error
		want            []string
	}{
		{"ready", true, false, nil, []string{"selected"}},
		{"paused", true, true, nil, nil},
		{"replayed", false, false, nil, nil},
		{"failed", true, false, domain.ErrConflict, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workerTest(t, func(t *testing.T, ctx context.Context) {
				q := &scriptedQueue{enqueue: usecase.EnqueueResult{Thread: "selected", Waiting: tc.waiting, Paused: tc.paused}, enqueueErr: tc.err}
				l := NewServer(ctx, Services{Queues: q}, nil)
				defer l.Close()
				_, err := l.Call(ctx, queued("incoming", "key"), Events{})
				l.workers.wg.Wait()
				if !errors.Is(err, tc.err) || !slices.Equal(q.runs, tc.want) {
					t.Fatal(q.runs, err)
				}
			})
		})
	}
}

func TestLocalQueueEditDoesNotStartABackgroundWorker(t *testing.T) {
	q := &scriptedQueue{}
	l := New(Services{Queues: q})
	req := control("one", "resume", "", "")
	if _, err := l.Call(t.Context(), req, Events{}); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil || len(q.runs) != 0 || !slices.Equal(q.changes, []usecase.QueueChange{req.Change}) {
		t.Fatal(q.runs, q.changes, err)
	}
}

func TestQueueEditWakesWorkerAndReloadsAChangedQueue(t *testing.T) {
	workerTest(t, func(t *testing.T, ctx context.Context) {
		q := &scriptedQueue{next: func(_ context.Context, n int) (domain.Status, error) {
			if n == 1 {
				return "", usecase.ErrQueueChanged
			}
			return "", nil
		}}
		l := NewServer(ctx, Services{Queues: q}, nil)
		defer l.Close()
		e := domain.Effect{Thread: "one", Key: "active"}
		done := make(chan struct{})
		l.running[e] = runHandle{done: done}
		req := control("one", "resume", "", "")
		if _, err := l.Call(ctx, req, Events{}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if n, w := l.Activity(); n != 1 || w != 1 || len(q.runs) != 0 {
			t.Fatal(n, w, q.runs)
		}
		l.mu.Lock()
		delete(l.running, e)
		close(done)
		l.mu.Unlock()
		l.workers.wg.Wait()
		if n, w := l.Activity(); n != 0 || w != 0 || !slices.Equal(q.runs, []string{"one", "one"}) ||
			!slices.Equal(q.changes, []usecase.QueueChange{req.Change}) {
			t.Fatal(n, w, q.runs, q.changes)
		}
	})
}

func TestClosedServerRejectsCallsBeforeRouting(t *testing.T) {
	l := NewServer(t.Context(), Services{}, nil)
	l.Close()
	if _, err := l.Call(t.Context(), initial("one"), Events{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestFailedQueueEditNeverWakesWorker(t *testing.T) {
	workerTest(t, func(t *testing.T, ctx context.Context) {
		q := &scriptedQueue{changeErr: domain.ErrStale}
		l := NewServer(ctx, Services{Queues: q}, nil)
		defer l.Close()
		_, err := l.Call(ctx, control("id", "resume", "", ""), Events{})
		l.workers.wg.Wait()
		if !errors.Is(err, domain.ErrStale) || len(q.runs) != 0 {
			t.Fatal(q.runs, err)
		}
	})
}

func TestClosedServerCannotAcceptWake(t *testing.T) {
	l := NewServer(t.Context(), Services{}, nil)
	peer := NewServer(t.Context(), Services{}, nil)
	defer peer.Close()
	if l.server == "" || l.server == peer.server {
		t.Fatal("server owners reused")
	}
	l.Close()
	// A wake racing with the server's cancellation must not be
	// delivered to a still-registered worker.
	ch := make(chan struct{}, 1)
	l.workers.wake["exiting"] = ch
	l.wake("exiting")
	if len(ch) != 0 {
		t.Fatal("signaled after cancellation")
	}
	delete(l.workers.wake, "exiting")
	l.wake("one")
	l.workers.wg.Wait()
	if _, ok := l.workers.wake["one"]; ok {
		t.Fatal("registered a worker after close")
	}
}

func TestWorkerCoalescesNotificationsUntilActiveTurnEnds(t *testing.T) {
	workerTest(t, func(t *testing.T, ctx context.Context) {
		q := &scriptedQueue{}
		l := NewServer(ctx, Services{Queues: q}, nil)
		defer l.Close()
		e := domain.Effect{Thread: "one", Key: "first"}
		done := make(chan struct{})
		l.running[e] = runHandle{done: done}
		if l.active("unrelated") != nil || l.active("one") != done {
			t.Fatal("wrong active turn")
		}
		l.wake("one")
		synctest.Wait()
		for range 3 {
			l.wake("one")
		}
		synctest.Wait()
		if len(q.runs) != 0 {
			t.Fatal("worker raced the active turn", q.runs)
		}
		l.mu.Lock()
		delete(l.running, e)
		close(done)
		l.mu.Unlock()
		l.workers.wg.Wait()
		if !slices.Equal(q.runs, []string{"one", "one"}) {
			t.Fatal("expected one coalesced wake", q.runs)
		}
	})
}

func TestServerStopsWhileWaitingForActiveTurn(t *testing.T) {
	workerTest(t, func(t *testing.T, ctx context.Context) {
		q := &scriptedQueue{}
		l := NewServer(ctx, Services{Queues: q}, nil)
		l.running[domain.Effect{Thread: "one"}] = runHandle{done: make(chan struct{})}
		l.wake("one")
		synctest.Wait()
		l.Close()
		if len(q.runs) != 0 || len(l.workers.wake) != 0 {
			t.Fatal("shutdown ran queued work")
		}
	})
}

func busyThenEmpty(_ context.Context, n int) (domain.Status, error) {
	if n == 1 {
		return "", domain.ErrBusy
	}
	return "", nil
}

func TestContestedThreadRechecksReservationAfterDelay(t *testing.T) {
	workerTest(t, func(t *testing.T, ctx context.Context) {
		q := &scriptedQueue{next: busyThenEmpty}
		l := NewServer(ctx, Services{Queues: q}, nil)
		defer l.Close()
		before := time.Now()
		l.drain(l.workers.ctx, "one")
		if time.Since(before) != 250*time.Millisecond || !slices.Equal(q.recoveries, []string{"one"}) || len(q.runs) != 2 {
			t.Fatal(q.recoveries, q.runs, time.Since(before))
		}
	})
}

func TestServerShutdownInterruptsContentionTimer(t *testing.T) {
	workerTest(t, func(t *testing.T, ctx context.Context) {
		q := &scriptedQueue{next: busyThenEmpty}
		l := NewServer(ctx, Services{Queues: q}, nil)
		before := time.Now()
		l.wake("one")
		synctest.Wait()
		l.Close()
		if len(q.runs) != 1 || len(q.recoveries) != 0 || time.Since(before) != 0 {
			t.Fatal(q.recoveries, q.runs, time.Since(before))
		}
	})
}

func TestFailedRecoveryPausesAndReportsBothErrors(t *testing.T) {
	workerTest(t, func(t *testing.T, ctx context.Context) {
		q := &scriptedQueue{next: busyThenEmpty, recoverErr: domain.ErrStale, changeErr: domain.ErrConflict}
		var reported error
		l := NewServer(ctx, Services{Queues: q}, func(id string, err error) {
			if id != "one" {
				t.Fatal(id)
			}
			reported = err
		})
		defer l.Close()
		l.drain(l.workers.ctx, "one")
		if len(q.runs) != 1 || len(q.changes) != 1 || q.changes[0].Action != "pause" || !errors.Is(reported, q.recoverErr) || !errors.Is(reported, q.changeErr) {
			t.Fatal(q.changes, reported)
		}
	})
}

func TestFailedDispatchPausesEvenWithoutAReportSink(t *testing.T) {
	workerTest(t, func(t *testing.T, ctx context.Context) {
		q := &scriptedQueue{next: func(context.Context, int) (domain.Status, error) { return "", domain.ErrMissing }}
		l := NewServer(ctx, Services{Queues: q}, nil)
		defer l.Close()
		l.drain(l.workers.ctx, "id")
		if len(q.changes) != 1 || q.changes[0].Action != "pause" || !slices.Equal(q.runs, []string{"id"}) {
			t.Fatal(q.changes, q.runs)
		}
	})
}

func TestEmptyQueueKeyCannotAdvanceTheWorker(t *testing.T) {
	workerTest(t, func(t *testing.T, ctx context.Context) {
		q := &scriptedQueue{missingKey: true, next: func(context.Context, int) (domain.Status, error) { return domain.Completed, nil }}
		l := NewServer(ctx, Services{Queues: q}, nil)
		defer l.Close()
		l.drain(l.workers.ctx, "thread")
		if len(q.runs) != 1 || len(q.changes) != 0 {
			t.Fatal(q.runs, q.changes)
		}
	})
}

func TestOnlyCompletedWorkAdvancesTheQueue(t *testing.T) {
	for _, status := range []domain.Status{domain.Completed, domain.Failed, domain.Interrupted, ""} {
		t.Run(string(status), func(t *testing.T) {
			workerTest(t, func(t *testing.T, ctx context.Context) {
				q := &scriptedQueue{next: func(_ context.Context, n int) (domain.Status, error) {
					if n == 1 {
						return status, nil
					}
					return "", nil
				}}
				l := NewServer(ctx, Services{Queues: q}, nil)
				defer l.Close()
				l.drain(l.workers.ctx, "id")
				want := 1
				if status == domain.Completed {
					want++
				}
				if len(q.runs) != want {
					t.Fatal(status, q.runs)
				}
			})
		})
	}
}

func TestCancellationDoesNotPauseQueuedWork(t *testing.T) {
	workerTest(t, func(t *testing.T, ctx context.Context) {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		q := &scriptedQueue{next: func(context.Context, int) (domain.Status, error) { cancel(); return "", context.Canceled }}
		l := NewServer(ctx, Services{Queues: q}, nil)
		defer l.Close()
		l.drain(l.workers.ctx, "id")
		if len(q.runs) != 1 || len(q.changes) != 0 {
			t.Fatal(q.changes, q.runs)
		}
	})
}
