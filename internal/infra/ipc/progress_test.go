package ipc

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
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

func TestProgressNotesThroughIPC(t *testing.T) {
	ctx, r := setup(t, func(_ context.Context, _ agent.Request, h agent.Hooks) (agent.Result, error) {
		h.Think("why ")
		h.Narrate("note ")
		return agent.Result{Text: "done"}, nil
	})
	var got strings.Builder
	think := func(s string) { got.WriteString("thinking:" + s) }
	if _, err := r.Call(ctx, start("notes"), host.Events{Details: true, Activity: func(activity.Event) {}, Thinking: think, Narration: func(s string) { got.WriteString("note:" + s) }}); err != nil {
		t.Fatal(err)
	}
	// Without a listener for notes they stay visible as reasoning.
	if _, err := r.Call(ctx, start("plain"), host.Events{Details: true, Activity: func(activity.Event) {}, Thinking: think}); err != nil {
		t.Fatal(err)
	}
	if got.String() != "thinking:why note:note thinking:why thinking:note " {
		t.Fatal(got.String())
	}
}

func TestDisconnectStopsATranslation(t *testing.T) {
	for _, op := range []host.Op{host.Translate, host.TranslateLocal} {
		testDisconnectStops(t, host.Request{Op: op, Value: new("why")})
	}
}

func TestConnectedTemporaryRunReturnsItsResult(t *testing.T) {
	ctx, r := setup(t, func(ctx context.Context, _ agent.Request, h agent.Hooks) (agent.Result, error) {
		h.Text("sum")
		select {
		case <-ctx.Done():
			return agent.Result{}, ctx.Err()
		case <-time.After(50 * time.Millisecond):
			return agent.Result{Text: "summary"}, nil
		}
	})
	q := start("sum")
	q.Submit.Temporary = true
	if got := call(t, ctx, r, q).Outcome.Turn; got.Status != domain.Completed || got.Reply.Text != "summary" {
		t.Fatal(got)
	}
	if rows := call(t, ctx, r, host.Request{Op: host.List}).Threads; len(rows) != 0 {
		t.Fatal(rows)
	}
}

func TestDisconnectStopsATemporaryRun(t *testing.T) {
	q := start("sum")
	q.Submit.Temporary = true
	testDisconnectStops(t, q)
}

func testDisconnectStops(t *testing.T, q host.Request) {
	t.Helper()
	started, stopped := make(chan struct{}), make(chan struct{})
	l := listener()
	s := &Server{token: secret(), api: stubExecutor(func(ctx context.Context, _ host.Request, _ host.Events) (host.Response, error) {
		close(started)
		<-ctx.Done()
		close(stopped)
		return host.Response{}, ctx.Err()
	})}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	go s.serve(ctx, l)
	client, disconnect := context.WithCancel(ctx)
	go func() { <-started; disconnect() }()
	if _, err := (Remote{dial: l.dial, token: s.token}).Call(client, q, host.Events{}); err == nil {
		t.Fatal("no error after disconnecting")
	}
	select {
	case <-stopped:
	case <-ctx.Done():
		t.Fatal("work kept running")
	}
	if ctx.Err() != nil {
		t.Fatal(ctx.Err())
	}
}
