//go:build !hiveunit

package host

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// With one notification and a single request the worker should execute
// once, observe the empty queue once, then exit without polling again.
type singleRequestQueue struct {
	Queues
	reads int
}

func (q *singleRequestQueue) RunNext(ctx context.Context, id, owner string, h agent.Hooks) (usecase.Outcome, error) {
	q.reads++
	if q.reads > 2 {
		return usecase.Outcome{}, errors.New("polled again after draining the queue")
	}
	return q.Queues.RunNext(ctx, id, owner, h)
}

func TestActivityAcrossOrdinaryAndQueuedRuns(t *testing.T) {
	synctest.Test(t, ordinaryAndQueuedRuns)
}
func ordinaryAndQueuedRuns(t *testing.T) {
	var l *Local
	l, ctx := serviceHost(t, func(ctx context.Context, q agent.Request, h agent.Hooks) (agent.Result, error) {
		running, workers := l.Activity()
		if running != 1 || (q.Key == "queued") != (workers == 1) || workers > 1 {
			t.Error(running, workers)
		}
		return agent.Result{}, nil
	})
	q := &singleRequestQueue{Queues: l.s.Queues}
	l.s.Queues = q
	callHost(t, ctx, l, initial("live"))
	callHost(t, ctx, l, queued("live", "queued"))
	waitWorkers(t, ctx, l)
	if q.reads != 2 {
		t.Errorf("worker read the queue %d times", q.reads)
	}
	for _, h := range []*Local{l, New(l.s)} {
		if running, workers := h.Activity(); running != 0 || workers != 0 {
			t.Error(running, workers)
		}
	}
}
