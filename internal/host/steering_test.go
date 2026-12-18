//go:build !hiveunit

package host

import (
	"context"
	"errors"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestApprovalSuspendsSteering(t *testing.T) {
	l, ctx := serviceHost(t, func(ctx context.Context, req agent.Request, h agent.Hooks) (agent.Result, error) {
		h.Steering(func(context.Context, string, string) (agent.Delivery, error) { return agent.Accepted, nil })
		if !h.Ask(req.Key, "read", "check") {
			t.Error("live client decision lost")
		}
		if !h.Ask(req.Key, "again", "check") {
			t.Error("second decision lost")
		}
		return agent.Result{}, nil
	})
	q := Request{Op: Steer, Key: "a", Submit: usecase.Submit{Thread: "a", Key: "direction", Text: "steer"}}
	calls := 0
	_, err := l.Call(ctx, initial("a"), Events{Confirm: func(context.Context, agent.Approval) agent.Decision {
		calls++
		if v := callHost(t, ctx, l, Request{Op: Status, Thread: "a"}).Status; v.CanSteer || v.Waiting != 0 {
			t.Fatal(v)
		}
		if _, err := l.Call(ctx, q, Events{}); !errors.Is(err, usecase.ErrSteerUnavailable) {
			t.Fatal(err)
		}
		return agent.Decision{Allow: true}
	}})
	if err != nil || calls != 2 {
		t.Fatal(calls, err)
	}
	line := callHost(t, ctx, l, Request{Op: Show, Thread: "a"}).Timeline
	if len(line.Turns) != 1 || len(line.Turns[0].Steers) != 0 {
		t.Fatal(line)
	}
}

func TestSteeringTimeoutKeepsReceiptAndDisablesChannel(t *testing.T) {
	var l *Local
	var ctx context.Context
	probe := Request{Op: Status, Thread: "a"}
	q := Request{Op: Steer, Key: "a", Submit: usecase.Submit{Thread: "a", Key: "extra", Text: "focus"}}
	calls := 0
	l, ctx = serviceHost(t, func(run context.Context, req agent.Request, h agent.Hooks) (agent.Result, error) {
		h.Steering(func(call context.Context, key, text string) (agent.Delivery, error) {
			calls++
			if callHost(t, call, l, probe).Status.CanSteer {
				t.Fatal("steering enabled while waiting for an acknowledgement")
			}
			if v := callHost(t, call, l, q).Steered; v.Delivery != agent.Pending {
				t.Fatal(v)
			}
			return agent.Unknown, context.DeadlineExceeded
		})
		if _, err := l.Call(ctx, q, Events{}); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		if callHost(t, ctx, l, probe).Status.CanSteer {
			t.Fatal("steering enabled after channel timeout")
		}
		if v := callHost(t, ctx, l, q).Steered; v.Delivery != agent.Unknown {
			t.Fatal(v)
		}
		next := q
		next.Submit.Key = "late"
		if _, err := l.Call(ctx, next, Events{}); !errors.Is(err, usecase.ErrSteerUnavailable) {
			t.Fatal(err)
		}
		return agent.Result{}, nil
	})
	callHost(t, ctx, l, initial("a"))
	if v := callHost(t, ctx, l, q).Steered; v.Delivery != agent.Unknown || calls != 1 {
		t.Fatal(v, calls)
	}
}

func TestStopDisablesSteeringBeforeDriverExits(t *testing.T) {
	var l *Local
	var ctx context.Context
	l, ctx = serviceHost(t, func(run context.Context, req agent.Request, h agent.Hooks) (agent.Result, error) {
		h.Steering(func(context.Context, string, string) (agent.Delivery, error) {
			t.Fatal("sent to a stopping provider")
			return agent.Unknown, nil
		})
		callHost(t, ctx, l, Request{Op: Stop, Thread: "a", Key: req.Key})
		if run.Err() == nil {
			t.Fatal("stop did not cancel the run")
		}
		v := callHost(t, ctx, l, Request{Op: Status, Thread: "a"}).Status
		if v.Thread.Active != req.Key || v.CanSteer {
			t.Fatal("turn still exiting must not advertise steering", v)
		}
		q := Request{Op: Steer, Key: req.Key, Submit: usecase.Submit{Thread: "a", Key: "late", Text: "focus"}}
		if _, err := l.Call(ctx, q, Events{}); !errors.Is(err, usecase.ErrSteerUnavailable) {
			t.Fatal(err)
		}
		return agent.Result{}, run.Err()
	})
	callHost(t, ctx, l, initial("a"))
}
