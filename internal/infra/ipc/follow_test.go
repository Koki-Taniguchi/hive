package ipc

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
)

func TestDetachedReconnectionStreamsOnceAndNeverConfirms(t *testing.T) {
	var runs atomic.Int32
	next := make(chan struct{})
	ctx, r := setup(t, func(run context.Context, q agent.Request, h agent.Hooks) (agent.Result, error) {
		runs.Add(1)
		h.Write("early")
		select {
		case <-run.Done():
			return agent.Result{}, run.Err()
		case <-next:
		}
		if h.Ask(q.Key, "danger", "no prompt") {
			t.Error("detached approval")
		}
		h.Write("later")
		return agent.Result{Text: "earlylater"}, nil
	})
	startTurn := start("join")
	startTurn.Detach = true
	call(t, ctx, r, startTurn)
	pending := call(t, ctx, r, host.Request{Op: host.Context, Thread: "join"})
	if pending.Pending == nil || pending.Pending.Key != "join" || pending.Pending.Prompt != "hello" {
		t.Fatal(pending)
	}
	q := host.Request{Op: host.Follow, Thread: "join", Key: "join"}
	lost, cancel := context.WithCancel(ctx)
	defer cancel()
	if _, err := r.Call(lost, q, host.Events{Text: func(s string) {
		if s != "early" {
			t.Error(s)
		}
		cancel()
	}}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	var b strings.Builder
	response, err := r.Call(ctx, q, host.Events{Text: func(s string) {
		b.WriteString(s)
		if s == "early" {
			close(next)
		}
	}, Confirm: func(context.Context, agent.Approval) agent.Decision {
		t.Error("unexpected confirmation")
		return agent.Decision{Allow: true}
	}})
	if err != nil || b.String() != "earlylater" || response.Outcome == nil || response.Outcome.Turn.Status != domain.Completed {
		t.Fatal(response, err, b.String())
	}
	if v := call(t, ctx, r, q); v.Outcome.Turn.Reply.Text != "earlylater" || runs.Load() != 1 {
		t.Fatal(v, runs.Load())
	}
}
