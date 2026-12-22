package ipc

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func sideQuestion(text string) host.Request {
	return host.Request{Op: host.Ask, Submit: usecase.Submit{Key: "why", Thread: "live", Text: text}}
}

func TestAskBesideADetachedTurn(t *testing.T) {
	finish := make(chan struct{})
	waiting, stopped := make(chan struct{}, 2), make(chan error, 2)
	ctx, r := setup(t, func(run context.Context, q agent.Request, _ agent.Hooks) (agent.Result, error) {
		if !q.ReadOnly {
			select {
			case <-run.Done():
				return agent.Result{}, run.Err()
			case <-finish:
				return agent.Result{Text: "done"}, nil
			}
		}
		if q.Model != "wait" {
			return agent.Result{Text: "answer", Usage: agent.Usage{Model: "actual"}}, nil
		}
		waiting <- struct{}{}
		<-run.Done()
		stopped <- run.Err()
		return agent.Result{}, run.Err()
	})
	live := start("live")
	live.Detach = true
	call(t, ctx, r, live)

	got := call(t, ctx, r, sideQuestion("why?"))
	if v := got.Aside; v == nil || v.Text != "answer" || v.Target != (policy.Target{Provider: "fake"}) || v.Usage.Model != "actual" || got.Outcome != nil {
		t.Fatal(got)
	}
	if _, err := r.Call(ctx, sideQuestion(" "), host.Events{}); err == nil {
		t.Fatal("accepted a blank question")
	}

	slow := sideQuestion("why?")
	slow.Submit.Model = "wait"
	// The setup deadline also cancels the server, so it must not have expired.
	released := func(name string) {
		t.Helper()
		if err := <-stopped; !errors.Is(err, context.Canceled) || ctx.Err() != nil {
			t.Fatal(name, err, ctx.Err())
		}
	}
	client, cancel := context.WithCancel(ctx)
	defer cancel()
	failed := make(chan error, 1)
	go func() { _, err := r.Call(client, slow, host.Events{}); failed <- err }()
	<-waiting
	cancel()
	released("canceled call")
	if err := <-failed; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}

	c, err := r.dial(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := json.NewEncoder(c).Encode(command{Version: version, Token: r.token, Request: slow}); err != nil {
		t.Fatal(err)
	}
	<-waiting
	c.Close()
	released("closed connection")

	close(finish)
	if v := call(t, ctx, r, host.Request{Op: host.Follow, Thread: "live", Key: "live"}); v.Outcome == nil || v.Outcome.Turn.Status != domain.Completed || v.Outcome.Turn.Reply.Text != "done" {
		t.Fatal(v)
	}
	if v := call(t, ctx, r, host.Request{Op: host.Show, Thread: "live"}); v.Timeline == nil || len(v.Timeline.Turns) != 1 {
		t.Fatal(v)
	}
}
