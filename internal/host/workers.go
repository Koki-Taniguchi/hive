package host

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"sync"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// Only a serving host owns workers. They outlive individual IPC clients and
// must exit before the server lease or database is released.
type workers struct {
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	wake   map[string]chan struct{} // protected by Local.mu
	report func(string, error)
}

func NewServer(parent context.Context, s Services, report func(string, error)) *Local {
	l := New(s)
	var id [16]byte
	rand.Read(id[:])
	l.server = hex.EncodeToString(id[:])
	ctx, cancel := context.WithCancel(parent)
	l.workers = &workers{ctx: ctx, cancel: cancel, wake: make(map[string]chan struct{}), report: report}
	return l
}

// Activity includes queue workers between their read and admission, even
// when the previous turn has finished and there is no active handle.
func (l *Local) Activity() (running, workers int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.workers != nil {
		workers = len(l.workers.wake)
	}
	return len(l.running), workers
}

func (l *Local) Close() error {
	if w := l.workers; w != nil {
		l.mu.Lock()
		w.cancel()
		l.mu.Unlock()
		w.wg.Wait()
	}
	return nil
}

// Coalesce notifications, including arrivals between the final empty read
// and worker exit. Unrelated threads never join a common dispatch queue.
func (l *Local) wake(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	w := l.workers
	if w == nil || w.ctx.Err() != nil {
		return
	}
	if signal, ok := w.wake[id]; ok {
		select {
		case signal <- struct{}{}:
		default:
		}
		return
	}
	signal := make(chan struct{}, 1)
	w.wake[id] = signal
	w.wg.Go(func() {
		for {
			l.drain(w.ctx, id)
			l.mu.Lock()
			select {
			case <-signal:
				l.mu.Unlock()
			default:
				delete(w.wake, id)
				l.mu.Unlock()
				return
			}
		}
	})
}

func (l *Local) active(id string) <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	for effect, handle := range l.running {
		if effect.Thread == id {
			return handle.done
		}
	}
	return nil
}

func (l *Local) drain(ctx context.Context, id string) {
	for ctx.Err() == nil {
		if done := l.active(id); done != nil {
			select {
			case <-ctx.Done():
				return
			case <-done:
			}
		}
		r, err := l.execute(ctx, Events{}, func(run context.Context, h agent.Hooks) (usecase.Outcome, error) {
			return l.s.RunNext(run, id, l.server, h)
		})
		switch {
		case errors.Is(err, domain.ErrBusy):
			// A direct client can predate this server. Wait without holding
			// a transaction and check for an abandoned reservation.
			select {
			case <-ctx.Done():
				return
			case <-time.After(250 * time.Millisecond):
			}
			if err = l.s.RecoverThread(ctx, id); err == nil {
				continue
			}
		case errors.Is(err, usecase.ErrQueueChanged):
			continue
		case err == nil:
			// An empty key means RunNext found no runnable request. Never
			// poll again without a completed, identified turn.
			if r.Outcome.Turn.Key == "" {
				return
			}
			if r.Outcome.Turn.Status == domain.Completed {
				continue
			}
			return
		}
		if ctx.Err() == nil {
			pauseErr := l.s.ChangeQueue(ctx, id, l.server, usecase.QueueChange{Action: "pause"})
			if report := l.workers.report; report != nil {
				report(id, errors.Join(err, pauseErr))
			}
		}
		return
	}
}
