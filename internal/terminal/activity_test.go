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
	want := "  #3 Command  failed  exit=7\n  #3 │ a\n  #3 │ b\n  #3 │ line1\n  #3 │ line2�\n  #3 │ next\n  #3 │ output truncated\n  #3 Command  failed  exit=7\n"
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

func TestLiveFullScriptsParallelAndFirstEventCompletion(t *testing.T) {
	script := "for i in 1 2 3; do\r\n\techo \"$i\" \x1b[31mhi\x1b[0m\r\n\r\ndone\r\n"
	longSingle := "grep -rn " + strings.Repeat("pattern_", 12) + " internal/terminal"
	failCode := 1

	api := fakeAPI(func(_ context.Context, _ host.Request, h host.Events) (host.Response, error) {
		// #1: multi-line Bash script, followed by #2 before #1 finishes (parallel).
		h.Activity(activity.Event{Item: activity.Item{Number: 1, Kind: activity.Command, State: activity.Running}, Tool: "Bash", Input: script})
		// #2: over-wide single-line Search input, finishes immediately after its own start.
		h.Activity(activity.Event{Item: activity.Item{Number: 2, Kind: activity.Search, State: activity.Running}, Tool: "Grep", Input: longSingle})
		h.Activity(activity.Event{Item: activity.Item{Number: 2, Kind: activity.Search, State: activity.Completed}, Tool: "Grep"})
		// #1 finishes later (parallel): repeated heading must stay one shortened line, not re-dump the script.
		h.Activity(activity.Event{Item: activity.Item{Number: 1, Kind: activity.Command, State: activity.Completed}, Tool: "Bash"})
		// #3: completion as the very first event with a multi-line script must print the full script.
		h.Activity(activity.Event{Item: activity.Item{Number: 3, Kind: activity.Command, State: activity.Failed, ExitCode: &failCode}, Tool: "Bash", Input: "set -e\n  echo boom\n"})
		// #4: delegated nested child calls: multi-line running + parallel completion + completion-as-first-event.
		h.Activity(activity.Event{Item: activity.Item{Number: 10004, Kind: activity.Delegate, State: activity.Running}, Input: "codex · check"})
		h.Activity(activity.Event{Parent: 10004, Agent: "codex", Item: activity.Item{Number: 10004001, Kind: activity.Command, State: activity.Running}, Tool: "Bash", Input: "lineA\n  lineB\n"})
		h.Activity(activity.Event{Parent: 10004, Agent: "codex", Item: activity.Item{Number: 10004002, Kind: activity.Read, State: activity.Running}, Input: "a.go"})
		h.Activity(activity.Event{Parent: 10004, Agent: "codex", Item: activity.Item{Number: 10004002, Kind: activity.Read, State: activity.Completed}})
		// Parallel nested completion of 10004001 stays one shortened line.
		h.Activity(activity.Event{Parent: 10004, Agent: "codex", Item: activity.Item{Number: 10004001, Kind: activity.Command, State: activity.Completed}, Tool: "Bash"})
		// Nested standalone completion (first event) with multi-line script prints full input on nested gutter.
		h.Activity(activity.Event{Parent: 10004, Agent: "codex", Item: activity.Item{Number: 10004003, Kind: activity.Edit, State: activity.Completed}, Tool: "Edit", Input: "first/path\nsecond/path", Output: "-old\n+new"})
		h.Activity(activity.Event{Item: activity.Item{Number: 10004, Kind: activity.Delegate, State: activity.Completed}, Input: "codex · check"})
		return host.Response{}, context.Canceled
	})

	var out, logs strings.Builder
	c := Client{API: api, ANSI: true, Interactive: true, Out: &out, Err: &logs, Width: func() int { return 60 }}
	if _, err := c.call(t.Context(), host.Request{Op: host.Send, Submit: usecase.Submit{Provider: "claude", Model: "opus"}}, false, nil); err != context.Canceled {
		t.Fatal(err)
	}
	if strings.Contains(logs.String(), "\x1b[31mhi") {
		t.Fatalf("raw escape leaked in script: %q", logs.String())
	}
	got := withoutSGR(logs.String())

	// Full multi-line script printed once on gutter with tab, blank line, neutralised ESC, no CR.
	wantBlock1 := "● Bash · claude/opus\n" +
		"  │ for i in 1 2 3; do\n" +
		"  │ \techo \"$i\" \ufffd[31mhi\ufffd[0m\n" +
		"  │ \n" +
		"  │ done\n"
	if strings.Count(got, wantBlock1) != 1 {
		t.Fatalf("expected full script block exactly once:\n%s", got)
	}
	// Parallel completion of #1 stays one line with shortened label and status.
	if !strings.Contains(got, "● Bash(for i in 1 2 3; do\\n\\techo") || !strings.Contains(got, "…)  done") {
		t.Fatalf("expected one-line shortened completion for parallel #1:\n%s", got)
	}
	// Over-wide non-Bash input expands without hard-wrapping or truncating.
	wantBlock2 := "● Grep · claude/opus\n  │ " + longSingle + "\n"
	if !strings.Contains(got, wantBlock2) || !strings.Contains(got, "  ⎿ done\n") {
		t.Fatalf("expected full over-wide Grep input:\n%s", got)
	}
	// Completion as first event prints full script and result on ⎿.
	wantBlock3 := "● Bash · claude/opus\n  │ set -e\n  │   echo boom\n  ⎿ failed · exit 1\n"
	if !strings.Contains(got, wantBlock3) {
		t.Fatalf("expected first-event completion to print full script:\n%s", got)
	}
	// Nested running script printed once on nested gutter; parallel nested completion stays one line.
	wantNested1 := "  ├─ ● Bash\n  │  │ lineA\n  │  │   lineB\n"
	if strings.Count(got, wantNested1) != 1 {
		t.Fatalf("expected nested multi-line script once:\n%s", got)
	}
	if !strings.Contains(got, "  ├─ ● Bash(lineA\\n  lineB)  done\n") {
		t.Fatalf("expected one-line parallel nested completion:\n%s", got)
	}
	// Nested standalone completion expands input + diff + ⎿ done.
	wantNested3 := "  ├─ ● Edit\n  │  │ first/path\n  │  │ second/path\n  │  │ -old\n  │  │ +new\n  │  ⎿ done\n"
	if !strings.Contains(got, wantNested3) {
		t.Fatalf("expected nested standalone completion with input and diff:\n%s", got)
	}
}

func TestLiveFailuresModeAndPlainVerboseScripts(t *testing.T) {
	failCode := 2
	// In failures mode, Running is suppressed so Failed is the first printed event and prints the full script.
	api := fakeAPI(func(_ context.Context, _ host.Request, h host.Events) (host.Response, error) {
		h.Activity(activity.Event{Item: activity.Item{Number: 1, Kind: activity.Command, State: activity.Running}, Tool: "Bash", Input: "cmd1\ncmd2"})
		h.Activity(activity.Event{Item: activity.Item{Number: 1, Kind: activity.Command, State: activity.Failed, ExitCode: &failCode}, Tool: "Bash"})
		return host.Response{}, context.Canceled
	})
	var out, logs strings.Builder
	c := Client{API: api, ANSI: true, Interactive: true, Activity: "failures", Out: &out, Err: &logs, Width: func() int { return 18 }}
	if _, err := c.call(t.Context(), host.Request{Op: host.Send, Submit: usecase.Submit{Provider: "claude", Model: "opus"}}, false, nil); err != context.Canceled {
		t.Fatal(err)
	}
	// At width 18, " · claude/opus" doesn't fit beside "● Bash" so agent is dropped, while full script and result remain visible.
	want := "● Bash\n  │ cmd1\n  │ cmd2\n  ⎿ failed · exit 2\n"
	if got := withoutSGR(logs.String()); !strings.Contains(got, want) || strings.Contains(got, "claude/opus") {
		t.Fatalf("failures mode narrow got:\n%q\nwant substring:\n%q", got, want)
	}

	// Plain verbose live output prints multi-line input once on #N │ rows and single-line inline.
	api2 := fakeAPI(func(_ context.Context, _ host.Request, h host.Events) (host.Response, error) {
		h.Activity(activity.Event{Item: activity.Item{Number: 1, Kind: activity.Command, State: activity.Running}, Tool: "Bash", Input: "one\ntwo\n"})
		h.Activity(activity.Event{Item: activity.Item{Number: 1, Kind: activity.Command, State: activity.Completed}, Tool: "Bash"})
		h.Activity(activity.Event{Item: activity.Item{Number: 2, Kind: activity.Command, State: activity.Completed}, Tool: "Bash", Input: "echo ok\r\n"})
		return host.Response{}, context.Canceled
	})
	logs.Reset()
	pc := Client{API: api2, Verbose: true, Out: &out, Err: &logs}
	if _, err := pc.call(t.Context(), host.Request{Op: host.Send}, false, nil); err != context.Canceled {
		t.Fatal(err)
	}
	wantPlain := "  #1 Bash  running\n  #1 │ one\n  #1 │ two\n  #1 Bash  done\n  #2 Bash  done  echo ok\n"
	if logs.String() != wantPlain {
		t.Fatalf("plain verbose got:\n%q\nwant:\n%q", logs.String(), wantPlain)
	}
}
