package ipc

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestSteerIsBoundToTheLiveRequest(t *testing.T) {
	ready, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	ctx, remote := setup(t, func(run context.Context, req agent.Request, h agent.Hooks) (agent.Result, error) {
		if req.Key == "owner" {
			h.Steering(func(call context.Context, id, text string) (agent.Delivery, error) {
				if id != "change" || text != "new input" {
					t.Error(id, text)
				}
				calls.Add(1)
				return agent.Accepted, nil
			})
		}
		close(ready)
		select {
		case <-run.Done():
			return agent.Result{}, run.Err()
		case <-release:
			return agent.Result{Text: "done"}, nil
		}
	})
	result := make(chan host.Response, 1)
	go func() {
		v, err := remote.Call(ctx, start("owner"), host.Events{})
		if err != nil {
			t.Error(err)
		}
		result <- v
	}()
	select {
	case <-ready:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	status := host.Request{Op: host.Status, Thread: "owner"}
	if v := call(t, ctx, remote, status).Status; !v.CanSteer || v.Thread.Active != "owner" || v.Waiting != 0 {
		t.Fatal(v)
	}
	q := host.Request{Op: host.Steer, Key: "owner", Submit: usecase.Submit{Thread: "owner", Key: "change", Text: "new input"}}
	reject := func(q host.Request) {
		t.Helper()
		if _, err := remote.Call(ctx, q, host.Events{}); err == nil {
			t.Fatal(q)
		}
	}
	stale := q
	stale.Key = "previous"
	reject(stale)
	stale = q
	stale.Submit.Thread = "other"
	reject(stale)
	for range 2 {
		v := call(t, ctx, remote, q).Steered
		if v.Delivery != agent.Accepted || v.Thread != "owner" || v.Key != "change" || v.Run != "owner" {
			t.Fatal(v)
		}
	}
	stale = q
	stale.Submit.Text = "different"
	reject(stale)
	close(release)
	select {
	case r := <-result:
		if r.Outcome == nil || r.Outcome.Turn.Status != domain.Completed || len(r.Outcome.Turn.Steers) != 1 || r.Outcome.Turn.Steers[0].Text != "new input" {
			t.Fatal(r)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if call(t, ctx, remote, q).Steered.Delivery != agent.Accepted || calls.Load() != 1 {
		t.Fatal(calls.Load())
	}
	if v := call(t, ctx, remote, status).Status; v.CanSteer || v.Thread.Active != "" {
		t.Fatal(v)
	}
	stale = q
	stale.Submit.Key = "late"
	reject(stale)
}

func TestSteerUnavailableNeverFallsBackToNewTurn(t *testing.T) {
	ctx, remote := setup(t, func(run context.Context, req agent.Request, h agent.Hooks) (agent.Result, error) {
		<-run.Done()
		return agent.Result{}, run.Err()
	})
	q := start("id")
	q.Detach = true
	call(t, ctx, remote, q)
	change := host.Request{Op: host.Steer, Key: "id", Submit: usecase.Submit{Thread: "id", Key: "control", Text: "extra"}}
	if _, err := remote.Call(ctx, change, host.Events{}); err == nil || err.Error() != usecase.ErrSteerUnavailable.Error() {
		t.Fatal(err)
	}
	v := call(t, ctx, remote, host.Request{Op: host.Show, Thread: "id"}).Timeline
	if len(v.Turns) != 1 || len(v.Turns[0].Steers) != 0 || v.Thread.Active != "id" {
		t.Fatal(v)
	}
	call(t, ctx, remote, host.Request{Op: host.Stop, Thread: "id", Key: "id"})
}
