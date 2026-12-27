package host

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/models"
)

// ModelWatch belongs to an interactive project or a long-lived server.
// Each CLI has one worker. A slow CLI cannot stall the others or the UI.
type ModelWatch struct {
	cancel    context.CancelFunc
	workers   sync.WaitGroup
	providers map[string]*modelWorker
	changed   chan struct{}
}

type modelWorker struct {
	request    chan struct{}
	generation atomic.Uint64
}

func WatchModels(ctx context.Context, api Executor, project string) *ModelWatch {
	ctx, cancel := context.WithCancel(ctx)
	w := &ModelWatch{cancel: cancel, providers: make(map[string]*modelWorker), changed: make(chan struct{}, 1)}
	for _, p := range models.Providers() {
		worker := &modelWorker{request: make(chan struct{}, 1)}
		w.providers[p] = worker
		w.workers.Go(func() {
			worker.watch(ctx, api, Request{Op: CheckModels, Project: project, Provider: p}, w.changed)
		})
	}
	return w
}

func (w *modelWorker) watch(ctx context.Context, api Executor, q Request, changed chan<- struct{}) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	var seen bool
	var previous time.Time
	for ctx.Err() == nil {
		run, cancel := context.WithTimeout(ctx, 20*time.Second)
		r, err := api.Call(run, q, Events{})
		cancel()
		if v := r.Models; err == nil && v != nil && v.Provider == q.Provider {
			// A command issued during an actual probe shares that probe. If the
			// timer only checked freshness, leave the command queued.
			if v.Refresh != "" {
				select {
				case <-w.request:
				default:
				}
			}
			// Another terminal or the server can publish a newer snapshot
			// between our timer ticks, without a local probe.
			if v.Refresh == "updated" || seen && !v.At.Equal(previous) {
				w.generation.Add(1)
				select {
				case changed <- struct{}{}:
				default:
				}
			}
			previous, seen = v.At, true
		}
		select {
		case <-ctx.Done(): // ends the loop
		case <-w.request:
			q.Refresh = true
		case <-ticker.C:
			q.Refresh = false
		}
	}
}

// Request checks one provider or, for an empty name, the whole catalog.
func (w *ModelWatch) Request(provider string) {
	for p, worker := range w.providers {
		if provider == "" || provider == p {
			select {
			case worker.request <- struct{}{}:
			default:
			}
		}
	}
}

func (w *ModelWatch) Changed() <-chan struct{} { return w.changed }

func (w *ModelWatch) Generation(provider string) uint64 {
	if worker := w.providers[provider]; worker != nil {
		return worker.generation.Load()
	}
	return 0
}

func (w *ModelWatch) Close() {
	w.cancel()
	w.workers.Wait()
}
