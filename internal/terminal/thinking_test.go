package terminal

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestThoughtPrinterCapsResetsAndFlushes(t *testing.T) {
	// Disabled or unstyled returns nil and all methods are safe no-ops.
	if p := newThoughtPrinter(&strings.Builder{}, style{}, "codex", nil, false, true); p != nil {
		t.Fatal("expected nil for unstyled")
	}
	var nilPrinter *thoughtPrinter
	if nilPrinter.write("x\n", nil) || nilPrinter.flush(nil) {
		t.Fatal("nil printer should not print")
	}
	nilPrinter.resetBlock()

	// Normal styled mode caps to 6 lines per block and resets after tool calls.
	var b strings.Builder
	pauses := 0
	pause := func() { pauses++ }
	p := newThoughtPrinter(&b, style{on: true}, "codex/gpt-6.3-astra", func() int { return 80 }, false, true)
	if p.write("", pause) {
		t.Fatal("empty delta should not print")
	}
	// Duplicate and blank lines are skipped.
	p.write("## **Checking** `render.go`\n\nChecking render.go\n", pause)
	for _, line := range []string{"step 2", "step 3", "step 4", "step 5", "step 6", "step 7", "step 8"} {
		p.write(line+"\n", pause)
	}
	p.resetBlock()
	p.write("after tool call", pause)
	if !p.flush(pause) {
		t.Fatal("expected flush to print buffered line")
	}
	if p.flush(pause) {
		t.Fatal("second flush should be empty")
	}

	got := withoutSGR(b.String())
	if !strings.Contains(got, "💭 codex/astra · thinking\n") {
		t.Fatalf("missing header:\n%s", got)
	}
	if !strings.Contains(got, "  │ Checking render.go\n") {
		t.Fatalf("missing normalized line:\n%s", got)
	}
	if !strings.Contains(got, "  │ … (thinking continues)\n") {
		t.Fatalf("missing cap notice:\n%s", got)
	}
	if strings.Contains(got, "step 7") {
		t.Fatalf("expected step 7 to be clipped:\n%s", got)
	}
	if strings.Count(got, "💭 codex/astra · thinking") != 2 || !strings.Contains(got, "  │ after tool call\n") {
		t.Fatalf("expected reset block to re-emit header and line:\n%s", got)
	}
	if pauses == 0 {
		t.Fatal("expected beforePrint callback to fire")
	}

	// Empty agent uses "Thinking" header, and verbose mode shows all lines without capping.
	b.Reset()
	vp := newThoughtPrinter(&b, style{on: true}, "", nil, true, true)
	for _, line := range []string{"1", "2", "3", "4", "5", "6", "7"} {
		vp.write(line+"\n", nil)
	}
	got = withoutSGR(b.String())
	if !strings.Contains(got, "💭 Thinking\n") || !strings.Contains(got, "  │ 7\n") || strings.Contains(got, "continues") {
		t.Fatalf("verbose thinking unexpected:\n%s", got)
	}
}

func TestHandleThinkingAndSuggestions(t *testing.T) {
	var out, errBuf strings.Builder
	c := Client{Out: &out, Err: &errBuf, ANSI: true}
	c.handleThinking("off")
	if !c.HideThinking || !strings.Contains(withoutSGR(out.String()), "display off") {
		t.Fatalf("off failed: hide=%v out=%q", c.HideThinking, out.String())
	}
	out.Reset()
	c.handleThinking("")
	if c.HideThinking || !strings.Contains(withoutSGR(out.String()), "enabled") {
		t.Fatalf("toggle failed: hide=%v out=%q", c.HideThinking, out.String())
	}
	out.Reset()
	c.handleThinking("on")
	if c.HideThinking {
		t.Fatal("expected on")
	}
	c.handleThinking("invalid")
	if !strings.Contains(errBuf.String(), "/thinking [on|off]") {
		t.Fatalf("expected usage error, got %q", errBuf.String())
	}

	// Tab completion and inline popup suggest /thinking and its on|off args.
	d := dialogue{provider: "codex"}
	comp := c.complete(d, "/think")
	if len(comp.Candidates) != 1 || !strings.HasPrefix(comp.Candidates[0], "/thinking") {
		t.Fatalf("expected /thinking completion, got %+v", comp)
	}
	pop := c.popup(d, "/thinking ", nil)
	if len(pop.Items) != 2 || pop.Items[0].Label != "on" || pop.Items[1].Label != "off" {
		t.Fatalf("unexpected /thinking popup: %+v", pop)
	}
}

func TestCallRendersThinkingSubagentThoughtsAndInlineEditDiffs(t *testing.T) {
	api := fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
		h.Started("t1", "k1")
		h.Thinking("Reviewing main.go\n")
		h.Thinking("Will patch greeting")
		// Top-level edit with inline diff.
		h.Activity(activity.Event{
			Item:  activity.Item{Number: 1, Kind: activity.Edit, State: activity.Running},
			Tool:  "Edit",
			Input: "main.go",
		})
		h.Activity(activity.Event{
			Item:   activity.Item{Number: 1, Kind: activity.Edit, State: activity.Completed},
			Tool:   "Edit",
			Output: " package main\n-old\n+new",
		})
		// Delegated subagent with thinking relay and nested edit diff.
		h.Activity(activity.Event{
			Item:  activity.Item{Number: 10001, Kind: activity.Delegate, State: activity.Running},
			Input: "agy/gemini-4-neon · fix test",
		})
		h.Activity(activity.Event{
			Item:   activity.Item{Number: 10001999, Kind: activity.Other, State: activity.Running},
			Tool:   "thinking",
			Parent: 10001,
			Agent:  "agy/gemini-4-neon",
			Delta:  true,
			Output: "Checking test assertions",
		})
		h.Activity(activity.Event{
			Item:   activity.Item{Number: 10001001, Kind: activity.Edit, State: activity.Running},
			Tool:   "Edit",
			Parent: 10001,
			Agent:  "agy/gemini-4-neon",
			Input:  "main_test.go",
		})
		h.Activity(activity.Event{
			Item:   activity.Item{Number: 10001001, Kind: activity.Edit, State: activity.Completed},
			Tool:   "Edit",
			Parent: 10001,
			Agent:  "agy/gemini-4-neon",
			Output: "-wantA\n+wantB",
		})
		h.Activity(activity.Event{
			Item:  activity.Item{Number: 10001, Kind: activity.Delegate, State: activity.Completed},
			Input: "agy/gemini-4-neon · fix test",
		})
		h.Thinking("Finalizing summary")
		h.Text("Done!")
		turn := displayedTurn()
		turn.At.Thread = "t1"
		turn.Key = q.Submit.Key
		turn.At.Target.Provider = "codex"
		turn.At.Target.Model = "gpt-6.3-astra"
		turn.Reply = agent.Result{Text: "Done!"}
		return host.Response{Outcome: &usecase.Outcome{Turn: turn}}, nil
	})

	var out, logs strings.Builder
	c := Client{API: api, ANSI: true, Interactive: true, Activity: "all", Out: &out, Err: &logs, Width: func() int { return 100 }}
	q := host.Request{Op: host.Send, Submit: usecase.Submit{Thread: "t1", Key: "k1", Provider: "codex", Model: "gpt-6.3-astra", Text: "update"}}
	if _, err := c.call(t.Context(), q, false, &host.Events{
		Confirm: func(context.Context, agent.Approval) agent.Decision { return agent.Decision{Allow: true} },
		Input:   func(context.Context, agent.Question) []string { return nil },
	}); err != nil {
		t.Fatal(err)
	}

	gotErr := withoutSGR(logs.String())
	for _, want := range []string{
		"💭 codex/astra · thinking",
		"  │ Reviewing main.go",
		"  │ Will patch greeting",
		"● Edit(main.go) · codex/astra",
		"  │ -old",
		"  │ +new",
		"  ├─ 💭 agy/neon · Checking test assertions",
		"  ├─ ● Edit(main_test.go)",
		"  │  │ -wantA",
		"  │  │ +wantB",
		"  │  ⎿ done",
		"  │ Finalizing summary",
	} {
		if !strings.Contains(gotErr, want) {
			t.Errorf("missing %q in stderr:\n%s", want, gotErr)
		}
	}
	// Diff lines should carry red/green ANSI coloring.
	if !strings.Contains(logs.String(), "\033[31m-old\033[0m") || !strings.Contains(logs.String(), "\033[32m+new\033[0m") {
		t.Fatalf("expected ANSI diff coloring in stderr:\n%q", logs.String())
	}
	// Divider appears before final streamed answer.
	if !strings.Contains(withoutSGR(out.String()), "────────") || !strings.Contains(withoutSGR(out.String()), "Done!") {
		t.Fatalf("unexpected stdout:\n%s", withoutSGR(out.String()))
	}
}

func TestInlineDiffTruncationTopLevelAndNested(t *testing.T) {
	var lines []string
	for i := range 20 {
		lines = append(lines, "+line"+strings.Repeat("x", i))
	}
	bigDiff := strings.Join(lines, "\n")

	// Top-level interactive caps at 16 lines and shows (+4 lines · /diff for full).
	c := Client{ANSI: true, Interactive: true, Activity: "all"}
	var b strings.Builder
	last := 0
	c.progressAt(&b, activity.Event{Item: activity.Item{Number: 1, Kind: activity.Edit, State: activity.Running}, Input: "big.go"}, &last)
	c.progressAt(&b, activity.Event{Item: activity.Item{Number: 1, Kind: activity.Edit, State: activity.Completed}, Output: bigDiff}, &last)
	got := withoutSGR(b.String())
	if !strings.Contains(got, "… (+4 lines · /diff for full)") {
		t.Fatalf("expected top-level clip notice:\n%s", got)
	}

	// Nested subagent edit (standalone completed without prior Running) caps at 12 lines (+8 lines).
	b.Reset()
	last = 10001
	c.progressAt(&b, activity.Event{
		Item:   activity.Item{Number: 10001002, Kind: activity.Edit, State: activity.Completed},
		Parent: 10001,
		Agent:  "agy/gemini-4-neon",
		Input:  "sub.go",
		Output: bigDiff,
	}, &last)
	got = withoutSGR(b.String())
	if !strings.Contains(got, "… (+8 lines · /diff for full)") {
		t.Fatalf("expected nested clip notice:\n%s", got)
	}

	// Verbose mode shows all 20 lines without clipping.
	vc := Client{ANSI: true, Interactive: true, Verbose: true, Activity: "all"}
	b.Reset()
	last = 0
	vc.progressAt(&b, activity.Event{Item: activity.Item{Number: 2, Kind: activity.Edit, State: activity.Completed}, Input: "big.go", Output: bigDiff}, &last)
	if strings.Contains(withoutSGR(b.String()), "/diff for full") {
		t.Fatalf("verbose should not clip:\n%s", withoutSGR(b.String()))
	}
}

func TestREPLThinkingCommandAndNonStreamedThoughtFlush(t *testing.T) {
	// Verify /thinking in REPL toggles HideThinking and non-streamed turns flush thinking before rendering.
	api := fakeAPI(func(_ context.Context, q host.Request, h host.Events) (host.Response, error) {
		h.Thinking("Trailing non-streamed thought")
		turn := displayedTurn()
		turn.At.Thread = q.Submit.ThreadID()
		turn.Key = q.Submit.Key
		turn.At.Target.Provider = "codex"
		turn.Reply = agent.Result{Text: "Final reply"}
		return host.Response{Outcome: &usecase.Outcome{Turn: turn}}, nil
	})
	var out, errBuf strings.Builder
	c := Client{API: api, ANSI: true, Interactive: true, Activity: "all", Out: &out, Err: &errBuf}
	if err := c.repl(t.Context(), launch{dir: "/tmp", provider: "codex"}, lineinput.New(strings.NewReader("/thinking off\n/thinking on\nhello\n/quit\n"), io.Discard)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(withoutSGR(errBuf.String()), "Trailing non-streamed thought") {
		t.Fatalf("expected flushed thought in stderr:\n%s", withoutSGR(errBuf.String()))
	}
	if !strings.Contains(withoutSGR(out.String()), "Final reply") {
		t.Fatalf("expected final reply in stdout:\n%s", withoutSGR(out.String()))
	}
}
