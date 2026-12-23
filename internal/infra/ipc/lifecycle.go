package ipc

import (
	"context"
	"errors"
	"os"
	"sync"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/host"
)

// Admission and the decision to stop share a lock. A disconnected client's
// turn is still a call until the host commits its final outcome.
type lifecycle struct {
	mu       sync.Mutex
	cfg      Settings
	activity func() (int, int)
	cancel   context.CancelFunc
	last     time.Time
	calls    int
	closing  bool
}

func newLifecycle(cfg Settings, api host.Executor, cancel context.CancelFunc) *lifecycle {
	l := &lifecycle{cfg: cfg, cancel: cancel, last: time.Now()}
	if a, ok := api.(interface{ Activity() (int, int) }); ok {
		l.activity = a.Activity
	}
	return l
}

func (l *lifecycle) enter(op host.Op) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closing {
		return false
	}
	// An attached terminal keeps the idle timer alive. Its background
	// checks can be cancelled at shutdown and never reserve a user call.
	if op == host.CheckModels {
		l.last = time.Now()
		return true
	}
	l.calls++
	return true
}

func (l *lifecycle) leave() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls--
	l.last = time.Now()
}

func (l *lifecycle) info() host.ServerInfo {
	state := host.ServerInfo{
		PID: os.Getpid(), IdleSeconds: int64(l.cfg.Idle / time.Second),
		Profile: l.cfg.Profile, Build: l.cfg.Build, Version: l.cfg.Version, Calls: l.calls,
	}
	if l.activity != nil {
		state.Running, state.Workers = l.activity()
	}
	return state
}

func busy(s host.ServerInfo) bool { return s.Calls != 0 || s.Running != 0 || s.Workers != 0 }

func (l *lifecycle) inspect(stop bool) (host.ServerInfo, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closing {
		return host.ServerInfo{}, errors.New("hive server is stopping")
	}
	v := l.info()
	if stop {
		if busy(v) {
			return v, errors.New("cannot stop while busy; wait for active runs and queued tasks to finish")
		}
		l.closing = true
	}
	return v, nil
}

// Status probes do not extend a server's lifetime. Timer callbacks use
// elapsed time so a racing completed command cannot be cut short.
func (l *lifecycle) remaining(now time.Time) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closing {
		return l.cfg.Idle
	}
	if busy(l.info()) {
		l.last = now
	}
	wait := l.cfg.Idle - now.Sub(l.last)
	if wait <= 0 {
		l.closing = true
		return 0
	}
	return wait
}

func (l *lifecycle) expire(ctx context.Context) {
	timer := time.NewTimer(l.cfg.Idle)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			wait := l.remaining(time.Now())
			if wait == 0 {
				l.cancel()
				return
			}
			timer.Reset(wait)
		}
	}
}

// watchBinary polls BinaryUpdated and stops the daemon cleanly as soon as it
// becomes completely idle (zero active runs, workers, or RPC calls), allowing
// the next request to launch the updated binary transparently.
func (l *lifecycle) watchBinary(ctx context.Context) {
	interval := l.cfg.BinaryCheckTick
	if interval <= 0 {
		interval = 5 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	updated := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !updated && l.cfg.BinaryUpdated() {
				updated = true
			}
			if !updated {
				continue
			}
			l.mu.Lock()
			if !l.closing && !busy(l.info()) {
				l.closing = true
				l.mu.Unlock()
				l.cancel()
				return
			}
			l.mu.Unlock()
		}
	}
}
