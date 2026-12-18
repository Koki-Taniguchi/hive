//go:build !hiveunit

package host

import (
	"context"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

func TestQuestionPausesOnlyItsOwnSteeringChannel(t *testing.T) {
	var l *Local
	var ctx context.Context
	active := func(id string) bool { return callHost(t, ctx, l, Request{Op: Status, Thread: id}).Status.CanSteer }
	l, ctx = serviceHost(t, func(run context.Context, req agent.Request, h agent.Hooks) (agent.Result, error) {
		h.Steering(func(context.Context, string, string) (agent.Delivery, error) { return agent.Accepted, nil })
		if !active(req.Key) {
			t.Fatal("not steering")
		}
		values := h.Answer(agent.Question{Run: req.Key, Origin: "claude", Text: "color?", Freeform: true})
		if req.Key == "interactive" && (len(values) != 1 || values[0] != "green") || req.Key == "unattended" && values != nil || !active(req.Key) {
			t.Fatal("question", req.Key, values)
		}
		return agent.Result{}, nil
	})
	_, err := l.Call(ctx, initial("interactive"), Events{Input: func(run context.Context, q agent.Question) []string {
		if active(q.Run) {
			t.Fatal("cannot steer while reading an answer")
		}
		callHost(t, ctx, l, initial("unattended"))
		return []string{"green"}
	}})
	if err != nil {
		t.Fatal(err)
	}
}
