package ipc

import (
	"context"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/host"
)

func TestIPCProgressFiltersAndOrdersToolEvents(t *testing.T) {
	ready, next := make(chan struct{}), make(chan struct{})
	ctx, r := setup(t, func(run context.Context, q agent.Request, h agent.Hooks) (agent.Result, error) {
		if !h.Details {
			t.Error("expected origin to negotiate details")
		}
		tr := activity.Trace{Observe: h.Activity, Details: h.Details}
		h.Write("A")
		tr.Start("private", activity.Command, "pwd")
		tr.Delta("private", "raw")
		close(ready)
		select {
		case <-next:
		case <-run.Done():
			return agent.Result{}, run.Err()
		}
		h.Write("B")
		tr.End("private", "", activity.Completed, new(0), "", "")
		h.Write("C")
		return agent.Result{Text: "ABC", Activity: tr.Close()}, nil
	})
	var owner, viewer strings.Builder
	done := make(chan error, 1)
	hooks := func(b *strings.Builder) host.Events {
		return host.Events{Details: true, Text: func(s string) { b.WriteString(s) }, Activity: func(e activity.Event) {
			if e.Delta {
				b.WriteString(e.Output)
				return
			}
			b.WriteString("[" + string(e.Item.State) + e.Input + "]")
			if b == &viewer && e.Item.State == activity.Running {
				close(next)
			}
		}}
	}
	go func() { _, err := r.Call(ctx, start("live"), hooks(&owner)); done <- err }()
	select {
	case <-ready:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	out, err := r.Call(ctx, host.Request{Op: host.Follow, Thread: "live", Key: "live"}, hooks(&viewer))
	if err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil || owner.String() != "A[runningpwd]rawB[completed]C" || viewer.String() != "A[running]B[completed]C" || len(out.Outcome.Turn.Reply.Activity.Items) != 1 {
		t.Fatal(err, owner.String(), viewer.String(), out)
	}
}

func TestIPCProgressNotRequested(t *testing.T) {
	ctx, r := setup(t, func(run context.Context, q agent.Request, h agent.Hooks) (agent.Result, error) {
		if h.Details {
			t.Error("unexpected details")
		}
		h.Activity(activity.Event{Item: activity.Item{Number: 1, Kind: activity.Command, State: activity.Running}, Input: "secret"})
		return agent.Result{}, nil
	})
	var event activity.Event
	_, err := r.Call(ctx, start("meta"), host.Events{Activity: func(e activity.Event) { event = e }})
	if err != nil || event.Item.Number != 1 || event.Input != "" {
		t.Fatal(err, event)
	}
	if _, err = r.Call(ctx, start("silent"), host.Events{Details: true}); err != nil {
		t.Fatal(err)
	}
}
