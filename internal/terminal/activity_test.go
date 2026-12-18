package terminal

import (
	"context"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestProgressVisibilityByState(t *testing.T) {
	for _, event := range []struct {
		kind    activity.Kind
		state   activity.State
		label   string
		problem bool
	}{
		{activity.Command, activity.Running, "Command  running", false},
		{activity.Edit, activity.Completed, "Edit  done", false},
		{activity.Read, activity.Failed, "Read  failed", true},
		{activity.Search, activity.Declined, "Search  declined", true},
		{activity.MCP, activity.Interrupted, "MCP  interrupted", true},
		{activity.Delegate, activity.Unknown, "Delegate  unknown", true},
		{activity.Other, activity.Failed, "Tool  failed", true},
		{activity.Edit, "other", "", false},
		{"other", activity.Failed, "", false},
	} {
		t.Run(string(event.kind)+"/"+string(event.state), func(t *testing.T) {
			e := activity.Event{Item: activity.Item{Kind: event.kind, State: event.state, Number: 7}, Input: "private", Output: "private", Truncated: true}
			for _, mode := range []string{"", "unexpected", "failures", "none", "final", "all"} {
				var b strings.Builder
				c := Client{Activity: mode}
				c.progress(&b, e)
				want := ""
				if event.label != "" && (mode == "all" || event.problem && mode != "none" && mode != "final") {
					want = "  #7 " + event.label + "\n"
				}
				if b.String() != want {
					t.Fatalf("%s got %q want %q", mode, b.String(), want)
				}
			}
		})
	}
}

func TestVerboseActivityDeliversEachDeltaOnce(t *testing.T) {
	c := Client{Activity: "none", Verbose: true}
	e := activity.Event{Item: activity.Item{Number: 3, Kind: activity.Command, State: activity.Failed, ExitCode: new(7)}, Input: "a\nb", Output: "line1\nline2\x1b\n"}
	var b strings.Builder
	c.progress(&b, e)
	e.Delta, e.Output, e.Truncated = true, "next", true
	c.progress(&b, e)
	e.Delta, e.Input, e.Output, e.Truncated = false, "", "", false
	c.progress(&b, e)
	want := "  #3 Command  failed  exit=7  a\\nb\n  #3 │ line1\n  #3 │ line2�\n  #3 │ next\n  #3 │ output truncated\n  #3 Command  failed  exit=7\n"
	if c.activityMode() != "all" || b.String() != want {
		t.Fatalf("got %q want %q", b.String(), want)
	}
}

func TestPastActivitySummaryIsScopedToHistory(t *testing.T) {
	item := activity.Item{Number: 1, Kind: activity.Read, State: activity.Failed}
	for _, tc := range []struct {
		mode          string
		show, limited bool
		want          string
	}{
		{"none", true, true, ""}, {"final", true, true, ""},
		{"", true, false, "  1 tool calls\n  #1 Read  failed\n"},
		{"", false, false, "  #1 Read  failed\n"},
		{"all", true, true, "  #1 Read  failed\n  showing first 256 tool calls\n"},
	} {
		var b strings.Builder
		c := Client{Activity: tc.mode}
		c.pastActivity(&b, activity.Log{}, true)
		c.pastActivity(&b, activity.Log{Items: []activity.Item{item}, Limited: tc.limited}, tc.show)
		if b.String() != tc.want {
			t.Fatalf("%+v got %q", tc, b.String())
		}
	}
}

func TestFinalPresentationNeverHidesErrorsOrHistory(t *testing.T) {
	var out, log strings.Builder
	c := Client{Out: &out, Err: &log, Activity: "final"}
	turn := domain.Turn{Status: domain.Completed, Reply: agent.Result{Text: "earlyfinished", FinalOffset: 5}}
	turn.Key, turn.At.Thread = "request", "thread"
	c.API = fakeAPI(func(ctx context.Context, _ host.Request, h host.Events) (host.Response, error) {
		if h.Text != nil || h.Activity != nil {
			t.Fatal("unexpected deltas")
		}
		return host.Response{Outcome: &usecase.Outcome{Turn: turn}}, nil
	})
	submit := usecase.Submit{Thread: turn.At.Thread, Key: turn.Key}
	for _, op := range []host.Op{host.Send, host.Follow} {
		out.Reset()
		if _, err := c.call(t.Context(), host.Request{Op: op, Submit: submit, Thread: turn.At.Thread, Key: turn.Key}, false, nil); err != nil || out.String() != "finished\n" {
			t.Fatal(out.String(), err)
		}
	}
	for _, op := range []host.Op{host.Context, host.Show} {
		out.Reset()
		c.render(op, host.Response{Timeline: &usecase.Timeline{Turns: []domain.Turn{turn}}}, "")
		if strings.Contains(out.String(), "early") != (op == host.Show) || !strings.Contains(out.String(), "finished") {
			t.Fatal(out.String())
		}
	}
	turn.Status = domain.Failed
	turn.Failure = "provider error"
	out.Reset()
	if _, err := c.call(t.Context(), host.Request{Op: host.Send, Submit: submit}, false, nil); err != nil || out.String() != "earlyfinished\n" || !strings.Contains(log.String(), turn.Failure) {
		t.Fatal(out.String(), log.String(), err)
	}
}
