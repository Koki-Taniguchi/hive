package ipc

import (
	"context"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// Every call opens a fresh connection, including the detached turn. The
// originating client cannot supply a background approval after disconnect.
func TestQueueAcrossClientConnections(t *testing.T) {
	release := make(chan struct{})
	ctx, remote := setup(t, func(run context.Context, req agent.Request, h agent.Hooks) (agent.Result, error) {
		if req.Key == "root" {
			select {
			case <-run.Done():
				return agent.Result{}, run.Err()
			case <-release:
			}
		}
		if h.Ask(req.Key, "tool", "decline") {
			t.Error("background prompt received approval")
		}
		return agent.Result{Text: req.Prompt}, nil
	})
	q := start("root")
	q.Detach = true
	if r := call(t, ctx, remote, q); r.Accepted == nil {
		t.Fatal(r)
	}
	add := host.Request{Op: host.Enqueue, Submit: usecase.Submit{Thread: "root", Key: "next", Text: "original"}}
	if r := call(t, ctx, remote, add); !r.Enqueued.Waiting || r.Enqueued.Replayed {
		t.Fatal(r)
	}
	if r := call(t, ctx, remote, add); !r.Enqueued.Replayed {
		t.Fatal("duplicate registration")
	}
	change := host.Request{Op: host.ChangeQueue, Thread: "root", Change: usecase.QueueChange{Action: "edit", Key: "next", Text: "revised"}}
	call(t, ctx, remote, change)
	list := host.Request{Op: host.Queue, Thread: "root"}
	if r := call(t, ctx, remote, list); len(r.Queue.Items) != 1 || r.Queue.Items[0].Text != "revised" {
		t.Fatal(r)
	}
	close(release)
	for {
		history := call(t, ctx, remote, host.Request{Op: host.Show, Thread: "root"}).Timeline
		if len(history.Turns) == 2 && history.Thread.Active == "" {
			if got := history.Turns[1]; got.Status != domain.Completed || got.Reply.Text != "revised" {
				t.Fatal(got)
			}
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(time.Millisecond):
		}
	}
	if r := call(t, ctx, remote, list); len(r.Queue.Items) != 0 {
		t.Fatal(r)
	}
}
