//go:build !hiveunit

package host

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/queue"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// Multi-step calls can block when an event is missing. Run such tests
// under synctest so the deadlines below are virtual even for a broken worker.
func serviceHost(t *testing.T, driver localDriver) (*Local, context.Context) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	base := testLocal(t, driver)
	l := NewServer(ctx, base.s, func(id string, err error) { t.Errorf("queue %q: %v", id, err) })
	t.Cleanup(func() { cancel(); l.Close() })
	return l, ctx
}

func callHost(t *testing.T, ctx context.Context, l *Local, q Request) Response {
	t.Helper()
	got, err := l.Call(ctx, q, Events{})
	if err != nil {
		t.Fatal(q, err)
	}
	return got
}

func waitWorkers(t *testing.T, ctx context.Context, l *Local) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		l.workers.wg.Wait()
		close(done)
	}()
	select {
	case <-ctx.Done():
		t.Fatal("worker did not exit", ctx.Err())
	case <-done:
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.workers.wake) != 0 {
		t.Fatal("worker leaked")
	}
}

func TestWorkersAreIndependentAndHonorEdits(t *testing.T) {
	synctest.Test(t, independentWorkers)
}

func independentWorkers(t *testing.T) {
	block, started := make(chan struct{}), make(chan struct{})
	other := make(chan struct{})
	var mu sync.Mutex
	var calls []string
	l, ctx := serviceHost(t, func(run context.Context, q agent.Request, h agent.Hooks) (agent.Result, error) {
		if h.Ask(q.Key, "tool", "background") {
			t.Error("approved without an active client")
		}
		mu.Lock()
		calls = append(calls, q.Key+":"+q.Prompt)
		mu.Unlock()
		switch q.Key {
		case "slow":
			close(started)
			select {
			case <-block:
			case <-run.Done():
				return agent.Result{}, run.Err()
			}
		case "independent":
			close(other)
		}
		return agent.Result{Text: q.Key}, nil
	})
	done := make(chan error, 1)
	go func() {
		_, err := l.Call(ctx, initial("slow"), Events{})
		done <- err
	}()
	select {
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case <-started:
	}
	for _, k := range []string{"one", "two", "three"} {
		if r := callHost(t, ctx, l, queued("slow", k)); !r.Enqueued.Waiting || r.Enqueued.Key != k {
			t.Fatal(r)
		}
	}
	callHost(t, ctx, l, control("slow", "cancel", "two", ""))
	callHost(t, ctx, l, control("slow", "edit", "one", "revised"))
	callHost(t, ctx, l, control("slow", "now", "three", ""))
	v := callHost(t, ctx, l, Request{Op: Queue, Thread: "slow"}).Queue
	if len(v.Items) != 2 || v.Items[0].Key != "three" || v.Items[1].Text != "revised" || v.Paused {
		t.Fatal(v)
	}
	callHost(t, ctx, l, initial("second"))
	callHost(t, ctx, l, queued("second", "independent"))
	select {
	case <-other:
	case <-ctx.Done():
		t.Fatal("blocked by unrelated thread")
	}
	close(block)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	waitWorkers(t, ctx, l)
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(calls, []string{"slow:start", "second:start", "independent:independent", "three:three", "one:revised"}) {
		t.Fatal(calls)
	}
}

func TestStopAndRestartKeepOnlyUnsentTail(t *testing.T) {
	for _, mode := range []string{"stop", "restart"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { stopAndRestart(t, mode) })
		})
	}
}

func stopAndRestart(t *testing.T, mode string) {
	started := make(chan struct{})
	l, ctx := serviceHost(t, func(run context.Context, q agent.Request, h agent.Hooks) (agent.Result, error) {
		if q.Key == "one" {
			close(started)
			<-run.Done()
			return agent.Result{}, run.Err()
		}
		return agent.Result{Text: q.Key}, nil
	})
	callHost(t, ctx, l, initial("a"))
	callHost(t, ctx, l, queued("a", "one"))
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	callHost(t, ctx, l, queued("a", "two"))
	callHost(t, ctx, l, queued("a", "three"))
	if mode == "stop" {
		callHost(t, ctx, l, Request{Op: Stop, Thread: "a", Key: "one"})
	} else {
		l.Close()
		if _, err := l.Call(ctx, queued("a", "after-close"), Events{}); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		l.wake("a")
		l = NewServer(ctx, l.s, nil)
		defer l.Close()
	}
	waitWorkers(t, ctx, l)
	q := callHost(t, ctx, l, Request{Op: Queue, Thread: "a"}).Queue
	if !q.Paused || len(q.Items) != 2 || q.Items[0].Key != "two" || q.Items[1].Key != "three" {
		t.Fatal(q)
	}
	callHost(t, ctx, l, control("a", "now", "three", ""))
	waitWorkers(t, ctx, l)
	q = callHost(t, ctx, l, Request{Op: Queue, Thread: "a"}).Queue
	if !q.Paused || len(q.Items) != 1 || q.Items[0].Key != "two" {
		t.Fatal(q)
	}
	callHost(t, ctx, l, control("a", "resume", "", ""))
	waitWorkers(t, ctx, l)
	line := callHost(t, ctx, l, Request{Op: Show, Thread: "a"}).Timeline
	if len(line.Turns) != 4 || line.Turns[1].Status != domain.Interrupted ||
		line.Turns[2].Key != "three" || line.Turns[3].Key != "two" || line.Thread.Active != "" {
		t.Fatal(line)
	}
}

func TestOfflineQueueAndPreflightFailure(t *testing.T) {
	synctest.Test(t, offlinePreflight)
}

func offlinePreflight(t *testing.T) {
	base := testLocal(t, func(ctx context.Context, q agent.Request, h agent.Hooks) (agent.Result, error) {
		return agent.Result{}, nil
	})
	defer base.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	callHost(t, ctx, base, initial("a"))
	if _, err := base.Call(ctx, queued("a", "x"), Events{}); err != queue.ErrOwner {
		t.Fatal(err)
	}
	report := make(chan string, 1)
	l := NewServer(ctx, base.s, func(id string, err error) {
		if err != nil {
			report <- id
		}
	})
	defer l.Close()
	lease, ok, err := l.s.Queues.(*usecase.Service).Locks.(interface {
		TryUpgrade(context.Context, string) (func(), bool, error)
	}).TryUpgrade(ctx, "test")
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	defer lease()
	callHost(t, ctx, l, queued("a", "x"))
	waitWorkers(t, ctx, l)
	select {
	case id := <-report:
		if id != "a" {
			t.Fatal(id)
		}
	default:
		t.Fatal("missing preflight failure")
	}
	v := callHost(t, ctx, base, Request{Op: Queue, Thread: "a"}).Queue
	if !v.Paused || len(v.Items) != 1 {
		t.Fatal(v)
	}
	if _, err := base.Call(ctx, control("a", "resume", "", ""), Events{}); err != queue.ErrOwner {
		t.Fatal(err)
	}
	callHost(t, ctx, base, control("a", "edit", "x", "new text"))
	callHost(t, ctx, base, control("a", "cancel", "x", ""))
}

// Observe a real failed lease attempt so the test cannot accidentally let
// the direct client finish before the server ever sees the contention.
type watchedLocks struct {
	usecase.Locks
	onAttempt func(bool)
}

func (l watchedLocks) TryThreadLock(ctx context.Context, id string) (func(), bool, error) {
	release, held, err := l.Locks.TryThreadLock(ctx, id)
	if err == nil {
		l.onAttempt(held)
	}
	return release, held, err
}

func TestServerWaitsForEarlierDirectClient(t *testing.T) {
	synctest.Test(t, earlierDirectClient)
}

func earlierDirectClient(t *testing.T) {
	began, release := make(chan struct{}), make(chan struct{})
	l, ctx := serviceHost(t, func(run context.Context, q agent.Request, h agent.Hooks) (agent.Result, error) {
		if q.Key == "first" {
			close(began)
			select {
			case <-release:
			case <-run.Done():
				return agent.Result{}, run.Err()
			}
		}
		return agent.Result{Text: q.Key}, nil
	})
	contended := make(chan struct{}, 1)
	service := l.s.Queues.(*usecase.Service)
	service.Locks = watchedLocks{service.Locks, func(held bool) {
		if !held {
			select {
			case contended <- struct{}{}:
			default:
			}
		}
	}}
	before := New(l.s)
	done := make(chan error, 1)
	go func() {
		_, err := before.Call(ctx, initial("first"), Events{})
		done <- err
	}()
	select {
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case <-began:
	}
	callHost(t, ctx, l, queued("first", "second"))
	select {
	case <-contended:
	case <-ctx.Done():
		t.Fatal("worker never observed the direct client's lease")
	}
	// Exercise recovery with a real, still-held lease.
	if err := l.s.RecoverThread(ctx, "first"); err != nil {
		t.Fatal(err)
	}
	if line := callHost(t, ctx, l, Request{Op: Show, Thread: "first"}).Timeline; line.Thread.Active != "first" {
		t.Fatal(line)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	waitWorkers(t, ctx, l)
	line := callHost(t, ctx, l, Request{Op: Show, Thread: "first"}).Timeline
	if len(line.Turns) != 2 || line.Turns[0].Status != domain.Completed || line.Turns[1].Key != "second" {
		t.Fatal(line)
	}
}
