package automation

import (
	"context"
	"errors"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/queue"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

type hostFunc func(host.Request) (host.Response, error)

func (f hostFunc) Call(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
	return f(q)
}

func TestRejectedInstructionWaitsInTheQueue(t *testing.T) {
	for delivery, steered := range map[agent.Delivery]bool{agent.Accepted: true, agent.Queued: true, agent.Unknown: true, agent.Rejected: false} {
		d := HostDispatcher{Host: hostFunc(func(q host.Request) (host.Response, error) {
			switch q.Op {
			case host.Follow:
				return host.Response{}, domain.ErrStale
			case host.Status:
				return host.Response{Status: &usecase.ThreadStatus{Thread: domain.Thread{ID: "thr", Active: "run"}, CanSteer: true}}, nil
			case host.Steer:
				return host.Response{Steered: &host.SteerResult{Thread: "thr", Run: "run", Key: "k", Delivery: delivery}}, nil
			case host.Enqueue:
				return host.Response{Enqueued: &usecase.EnqueueResult{Thread: "thr", Key: "k"}}, nil
			}
			return host.Response{}, errors.New("unexpected " + string(q.Op))
		})}
		res, err := d.Dispatch(t.Context(), DispatchRequest{ThreadID: "thr", SteerIfBusy: true, Key: "k", Prompt: "x"})
		if err != nil || res.Steered != steered || res.Enqueued == steered {
			t.Errorf("%s: %+v %v", delivery, res, err)
		}
	}
}

// A conversation of its own can only be busy with an earlier try.
func TestBusyConversationOfTheRequestIsRunning(t *testing.T) {
	d := HostDispatcher{Host: hostFunc(func(q host.Request) (host.Response, error) {
		switch q.Op {
		case host.Follow:
			return host.Response{}, domain.ErrStale
		case host.Enqueue:
			return host.Response{}, queue.ErrOwner
		}
		return host.Response{}, domain.ErrBusy
	})}
	for thread, running := range map[string]bool{"": true, "thr": false} {
		res, err := d.Dispatch(t.Context(), DispatchRequest{ThreadID: thread, Key: "k", Prompt: "x", Project: "/p"})
		if !errors.Is(err, domain.ErrBusy) || res.Running != running {
			t.Errorf("thread %q: %+v %v", thread, res, err)
		}
	}
}
