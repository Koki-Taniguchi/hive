//go:build !hiveunit

package host

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// Interleave an external edit in the gap before the worker obtains the
// turn lock. It must reload, not pause or deliver the superseded message.
func TestWorkerReloadsAfterExternalEdit(t *testing.T) {
	synctest.Test(t, reloadAfterExternalEdit)
}
func reloadAfterExternalEdit(t *testing.T) {
	l, ctx := serviceHost(t, func(ctx context.Context, q agent.Request, h agent.Hooks) (agent.Result, error) {
		return agent.Result{Text: q.Prompt}, nil
	})
	callHost(t, ctx, l, initial("thread"))
	callHost(t, ctx, l, Request{Op: Organize, Thread: "thread", Edit: usecase.ThreadChange{Action: "rename", Value: "new title"}})
	var once sync.Once
	service := l.s.Queues.(*usecase.Service)
	service.Locks = watchedLocks{service.Locks, func(held bool) {
		if held {
			once.Do(func() {
				err := l.s.ChangeQueue(ctx, "thread", l.server, usecase.QueueChange{Action: "edit", Key: "next", Text: "replacement"})
				if err != nil {
					t.Error(err)
				}
			})
		}
	}}
	callHost(t, ctx, l, queued("thread", "next"))
	waitWorkers(t, ctx, l)
	v := callHost(t, ctx, l, Request{Op: Show, Thread: "thread"}).Timeline
	if v.Thread.Title != "new title" || len(v.Turns) != 2 || v.Turns[1].Reply.Text != "replacement" {
		t.Fatal(v)
	}
}

func TestSteeringAndStatusDuringOneLiveTurn(t *testing.T) {
	var l *Local
	var ctx context.Context
	l, ctx = serviceHost(t, func(run context.Context, q agent.Request, h agent.Hooks) (agent.Result, error) {
		h.Steering(func(ctx context.Context, key, text string) (agent.Delivery, error) {
			if key != "edit" || text != "focus" {
				t.Fatal(key, text)
			}
			return agent.Accepted, nil
		})
		status := callHost(t, ctx, l, Request{Op: Status, Thread: "thread"}).Status
		if !status.CanSteer || status.Thread.Active != "thread" {
			t.Fatal(status)
		}
		v := callHost(t, ctx, l, Request{Op: Steer, Key: q.Key, Submit: usecase.Submit{Thread: "thread", Key: "edit", Text: "focus"}})
		if v.Steered.Delivery != agent.Accepted {
			t.Fatal(v)
		}
		if !callHost(t, ctx, l, Request{Op: Status, Thread: "thread"}).Status.CanSteer {
			t.Fatal("steering disabled after a successful acknowledgement")
		}
		return agent.Result{}, nil
	})
	v := callHost(t, ctx, l, initial("thread"))
	if len(v.Outcome.Turn.Steers) != 1 || v.Outcome.Turn.Steers[0].Text != "focus" {
		t.Fatal(v)
	}
}
