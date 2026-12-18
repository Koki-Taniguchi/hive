//go:build !hiveunit

package host

import (
	"context"
	"reflect"
	"testing"
	"testing/synctest"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
)

func TestProgressAndWaitReason(t *testing.T) {
	synctest.Test(t, progressAndWaitReason)
}

func progressAndWaitReason(t *testing.T) {
	var l *Local
	var ctx context.Context
	check := func(reason string, running, finished int) {
		t.Helper()
		v := callHost(t, ctx, l, Request{Op: Status, Thread: "live"}).Status
		if v.WaitingFor != reason || v.RunningTools != running || v.FinishedTools != finished {
			t.Fatal(v)
		}
	}
	l, ctx = serviceHost(t, func(run context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
		if h.Details {
			t.Fatal("unexpected details")
		}
		tr := activity.Trace{Observe: h.Activity, Details: true}
		tr.Start("a", activity.Command, "private")
		tr.Start("b", activity.Read, "path")
		tr.Delta("a", "secret")
		check("", 2, 0)
		if !h.Ask(r.Key, "allow?", "only origin can decide") {
			t.Fatal("approval")
		}
		tr.End("a", "", activity.Completed, new(0), "", "more")
		check("", 1, 1)
		if len(h.Answer(agent.Question{Run: r.Key, Origin: "claude", Text: "why?", Freeform: true})) != 1 {
			t.Fatal("answer")
		}
		report := tr.Close()
		check("", 0, 2)
		return agent.Result{Activity: report}, nil
	})
	var got []activity.Event
	v, err := l.Call(ctx, initial("live"), Events{
		Activity: func(e activity.Event) {
			if e.Input != "" || e.Output != "" || e.Delta || e.Truncated {
				t.Fatal("unexpected data", e)
			}
			got = append(got, e)
		},
		Input: func(context.Context, agent.Question) []string { check("input", 1, 1); return []string{"yes"} },
		Confirm: func(context.Context, agent.Approval) agent.Decision {
			check("approval", 2, 0)
			return agent.Decision{Allow: true}
		},
	})
	if err != nil || len(got) != 4 {
		t.Fatal(err, got)
	}
	check("", 0, 0)
	if running, _ := l.Activity(); running != 0 {
		t.Fatal("completed request still owns a stream")
	}
	*v.Outcome.Turn.Reply.Activity.Items[0].ExitCode = 9
	v.Outcome.Turn.Reply.Activity.Items[1].State = activity.Completed
	saved := callHost(t, ctx, l, Request{Op: Follow, Thread: "live", Key: "live"})
	if items := saved.Outcome.Turn.Reply.Activity.Items; !reflect.DeepEqual(items, []activity.Item{got[2].Item, got[3].Item}) {
		t.Fatal(items)
	}
}
