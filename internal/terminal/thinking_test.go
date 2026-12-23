package terminal

import (
	"context"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestThoughtPrinterWrapsResetsAndFlushes(t *testing.T) {
	// Disabled or unstyled returns nil and all methods are safe no-ops.
	if p := newThoughtPrinter(&strings.Builder{}, style{}, "codex", nil, true); p != nil {
		t.Fatal("expected nil for unstyled")
	}
	if p := newThoughtPrinter(&strings.Builder{}, style{on: true}, "codex", nil, false); p != nil {
		t.Fatal("expected nil when disabled")
	}
	var nilPrinter *thoughtPrinter
	if nilPrinter.write("x\n", nil) || nilPrinter.flush(nil) {
		t.Fatal("nil printer should not print")
	}
	nilPrinter.resetBlock()

	// Normal styled mode shows more than 6 lines without capping and resets after tool calls.
	var b strings.Builder
	pauses := 0
	pause := func() { pauses++ }
	p := newThoughtPrinter(&b, style{on: true}, "codex/gpt-6.3-astra", func() int { return 80 }, true)
	if p.write("", pause) {
		t.Fatal("empty delta should not print")
	}
	// Duplicate and blank lines are skipped; control sequences are neutralised.
	p.write("## **Checking** `render.go`\n\nChecking render.go\n", pause)
	for _, line := range []string{"step 2", "step 3", "step 4", "step 5", "step 6", "step 7", "step 8 \x1b[31mdanger\x1b[0m"} {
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
	if !strings.Contains(got, "💭 codex/gpt-6.3-astra · thinking\n") {
		t.Fatalf("missing header:\n%s", got)
	}
	if !strings.Contains(got, "  │ Checking render.go\n") {
		t.Fatalf("missing normalized line:\n%s", got)
	}
	if strings.Contains(got, "continues") {
		t.Fatalf("unexpected cap notice:\n%s", got)
	}
	if !strings.Contains(got, "  │ step 7\n") || !strings.Contains(got, "  │ step 8 \ufffd[31mdanger\ufffd[0m\n") {
		t.Fatalf("expected all lines with neutralised escapes:\n%s", got)
	}
	if strings.Contains(b.String(), "\x1b[31m") {
		t.Fatalf("raw escape leaked in thought: %q", b.String())
	}
	if strings.Count(got, "💭 codex/gpt-6.3-astra · thinking") != 2 || !strings.Contains(got, "  │ after tool call\n") {
		t.Fatalf("expected reset block to re-emit header and line:\n%s", got)
	}
	if pauses == 0 {
		t.Fatal("expected beforePrint callback to fire")
	}

	// Empty agent uses "Thinking" header, and narrow Japanese lines wrap without overflowing.
	b.Reset()
	const narrow = 15
	jp := newThoughtPrinter(&b, style{on: true}, "", func() int { return narrow }, true)
	jp.write("日本語の長い思考テキストを最後まで折り返して表示する\n", nil)
	got = withoutSGR(b.String())
	if !strings.HasPrefix(got, "💭 Thinking\n") {
		t.Fatalf("expected Thinking header:\n%s", got)
	}
	lines := strings.Split(strings.TrimSuffix(got, "\n"), "\n")
	if len(lines) < 5 {
		t.Fatalf("expected wrapped rows at width %d:\n%s", narrow, got)
	}
	var rejoined strings.Builder
	for _, row := range lines[1:] {
		if !strings.HasPrefix(row, "  │ ") {
			t.Fatalf("missing gutter on wrapped row %q", row)
		}
		if w := lineinput.VisibleWidth(row); w > narrow {
			t.Fatalf("row overflowed width %d (%d cells): %q", narrow, w, row)
		}
		rejoined.WriteString(strings.TrimPrefix(row, "  │ "))
	}
	if rejoined.String() != "日本語の長い思考テキストを最後まで折り返して表示する" {
		t.Fatalf("wrapped text lost characters: %q", rejoined.String())
	}
}

func TestChildThoughtWrapsWithoutOverflow(t *testing.T) {
	// Normal narrow width wraps onto "  │ " continuation rows and keeps Japanese intact.
	var b strings.Builder
	const narrow = 34
	if !writeChildThought(&b, style{on: true}, "agy/gemini-4-neon", "日本語のサブエージェント思考を最後まで表示する\x1b[31m!", false, narrow) {
		t.Fatal("expected child thought to print")
	}
	if strings.Contains(b.String(), "\x1b[31m") {
		t.Fatalf("raw escape leaked in child thought: %q", b.String())
	}
	got := withoutSGR(b.String())
	rows := strings.Split(strings.TrimSuffix(got, "\n"), "\n")
	if len(rows) < 3 {
		t.Fatalf("expected wrapped child thought rows:\n%s", got)
	}
	if !strings.HasPrefix(rows[0], "  ├─ 💭 agy/gemini-4-neon · ") {
		t.Fatalf("unexpected first row: %q", rows[0])
	}
	var rejoined strings.Builder
	rejoined.WriteString(strings.TrimPrefix(rows[0], "  ├─ 💭 agy/gemini-4-neon · "))
	for _, row := range rows {
		if w := lineinput.VisibleWidth(row); w > narrow {
			t.Fatalf("child thought row overflowed width %d (%d cells): %q", narrow, w, row)
		}
	}
	for _, row := range rows[1:] {
		if !strings.HasPrefix(row, "  │ ") {
			t.Fatalf("continuation row missing gutter: %q", row)
		}
		rejoined.WriteString(strings.TrimPrefix(row, "  │ "))
	}
	if rejoined.String() != "日本語のサブエージェント思考を最後まで表示する\ufffd[31m!" {
		t.Fatalf("child thought lost text: %q", rejoined.String())
	}

	// Ultra-narrow width where even the first rune cannot sit beside the header puts text on gutter rows.
	b.Reset()
	const tiny = 16
	if !writeChildThought(&b, style{on: true}, "agy/gemini-4-neon", "日本語テスト", false, tiny) {
		t.Fatal("expected tiny child thought to print")
	}
	got = withoutSGR(b.String())
	rows = strings.Split(strings.TrimSuffix(got, "\n"), "\n")
	if len(rows) < 2 || !strings.HasPrefix(rows[1], "  │ ") {
		t.Fatalf("expected gutter continuation on tiny width:\n%s", got)
	}
	for _, row := range rows {
		if w := lineinput.VisibleWidth(row); w > tiny {
			t.Fatalf("tiny child thought overflowed %d (%d cells): %q", tiny, w, row)
		}
	}
	// Blank input returns false and prints nothing.
	b.Reset()
	if writeChildThought(&b, style{on: true}, "agy/neon", "  \n\t ", false, 40) || b.Len() != 0 {
		t.Fatalf("blank child thought should print nothing: %q", b.String())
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
		"💭 codex/gpt-6.3-astra · thinking",
		"  │ Reviewing main.go",
		"  │ Will patch greeting",
		"● Edit(main.go) · codex/gpt-6.3-astra",
		"  │ -old",
		"  │ +new",
		"  ├─ 💭 agy/gemini-4-neon · Checking test assertions",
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

func TestWrapProseKeepsWordsAndWideRunesWithinWidth(t *testing.T) {
	for _, tc := range []struct {
		text  string
		width int
		want  []string
	}{
		{"short", 10, []string{"short"}},
		{"", 10, []string{""}},
		{"below 10000 is 9973", 10, []string{"below", "10000 is", "9973"}},
		{"exactly ten chars", 11, []string{"exactly ten", "chars"}},
		{"a bcdefghijklmnop", 10, []string{"a bcdefghi", "jklmnop"}},
		{"a 日本語の長い文章", 10, []string{"a 日本語の", "長い文章"}},
		{"日本", 1, []string{"日", "本"}},
	} {
		if got := wrapProse(tc.text, tc.width); !slices.Equal(got, tc.want) {
			t.Errorf("wrapProse(%q, %d) = %q, want %q", tc.text, tc.width, got, tc.want)
		}
	}
}

func TestThinkingOffAlsoHidesTheSpinnerSnippet(t *testing.T) {
	for _, hide := range []bool{false, true} {
		var logs strings.Builder
		c := Client{ANSI: true, Interactive: true, HideThinking: hide, Out: io.Discard, Err: &logs, Width: func() int { return 120 }, API: fakeAPI(func(_ context.Context, _ host.Request, h host.Events) (host.Response, error) {
			h.Started("t", "k")
			if h.Thinking != nil {
				h.Thinking("HIDDEN_TOKEN\n")
			}
			return host.Response{}, context.Canceled
		})}
		_, _ = c.call(t.Context(), host.Request{Op: host.Send}, false, nil)
		if strings.Contains(logs.String(), "HIDDEN_TOKEN") == hide {
			t.Fatalf("hide=%v: %q", hide, logs.String())
		}
	}
}

func TestResultsDoNotHangUnderReasoning(t *testing.T) {
	run := func(think func(host.Events)) string {
		var logs strings.Builder
		c := Client{ANSI: true, Interactive: true, Out: io.Discard, Err: &logs, Width: func() int { return 100 }, API: fakeAPI(func(_ context.Context, _ host.Request, h host.Events) (host.Response, error) {
			item := activity.Item{Number: 1, Kind: activity.Command, State: activity.Running}
			h.Activity(activity.Event{Item: item, Tool: "Bash", Input: "echo first"})
			think(h)
			item.State = activity.Completed
			h.Activity(activity.Event{Item: item, Tool: "Bash"})
			return host.Response{}, context.Canceled
		})}
		_, _ = c.call(t.Context(), host.Request{Op: host.Send}, false, nil)
		return withoutSGR(logs.String())
	}
	child := func(h host.Events) {
		h.Activity(activity.Event{Item: activity.Item{Number: 10001999, Kind: activity.Other, State: activity.Running}, Tool: "thinking", Parent: 10001, Agent: "pi", Delta: true, Output: "child note"})
	}
	for name, think := range map[string]func(host.Events){
		"line":    func(h host.Events) { h.Thinking("own note\n") },
		"partial": func(h host.Events) { h.Thinking("own note") },
		"child":   child,
	} {
		if got := run(think); !strings.Contains(got, "● Bash(echo first)  done") || strings.Contains(got, "⎿") {
			t.Errorf("%s: %s", name, got)
		}
	}
	// A parent line still being written must come before the child's note.
	got := run(func(h host.Events) { h.Thinking("own note"); child(h) })
	if own, note := strings.LastIndex(got, "│ own note"), strings.Index(got, "child note"); own < 0 || own > note {
		t.Error(got)
	}
}

func TestReasoningKeepsSignsListsAndRepeatsAfterTools(t *testing.T) {
	var b strings.Builder
	p := newThoughtPrinter(&b, style{on: true}, "", nil, true)
	p.write("## Plan\n##\n-1 is the limit\n- item\n#12 is open\n`# a comment`\nsame\nsame\n", nil)
	p.resetBlock()
	p.write("same\n", nil)
	want := "💭 Thinking\n  │ Plan\n  │\n  │ -1 is the limit\n  │ - item\n  │ #12 is open\n  │ # a comment\n  │ same\n\n💭 Thinking\n  │ same\n"
	if got := withoutSGR(b.String()); got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

func TestProgressNotesAreUnderlinedApartFromReasoning(t *testing.T) {
	const dimmed, underlined = "\x1b[2m", "\x1b[2;4m"
	var b strings.Builder
	p := newThoughtPrinter(&b, style{on: true}, "claude/opus", func() int { return 40 }, true)
	if !p.write("First.\nSame paragraph.\n\n\nSecond.\n\nunfinished", nil) || !p.narrate("Now the tests.\n", nil) {
		t.Fatal("nothing printed")
	}
	p.narrate("Then the docs.", nil)
	p.write("Third.\n", nil)
	want := "💭 claude/opus · thinking\n  │ First.\n  │ Same paragraph.\n  │\n  │ Second.\n  │\n  │ unfinished\n  │\n  │ Now the tests.\n  │\n  │ Then the docs.\n  │\n  │ Third.\n"
	if got := withoutSGR(b.String()); got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	for line, sgr := range map[string]string{"First.": dimmed, "unfinished": dimmed, "Third.": dimmed, "Now the tests.": underlined, "Then the docs.": underlined} {
		if !strings.Contains(b.String(), sgr+line+"\x1b[") {
			t.Fatalf("%q is not %q in %q", line, sgr, b.String())
		}
	}
	// The same words are not a repeat when only one of them is a note.
	b.Reset()
	p.narrate("Third.", nil)
	p.write("Third.\n", nil)
	if got := withoutSGR(b.String()); got != "  │\n  │ Third.\n  │\n  │ Third.\n" {
		t.Fatalf("%q", got)
	}
	// A note without reasoning before it starts its own block.
	b.Reset()
	p.resetBlock()
	p.narrate("Alone.", nil)
	if got := withoutSGR(b.String()); got != "\n💭 claude/opus · thinking\n  │ Alone.\n" {
		t.Fatalf("%q", got)
	}
	b.Reset()
	if writeChildThought(&b, style{on: true}, "claude/opus", "Child note.", true, 60); !strings.Contains(b.String(), underlined+"Child note.") {
		t.Fatalf("%q", b.String())
	}
	var hidden *thoughtPrinter
	hidden.separate()
	if hidden.narrate("x", nil) {
		t.Fatal("printed while hidden")
	}
}

func TestSavedProgressNotes(t *testing.T) {
	log := activity.Log{Thoughts: []activity.Thought{{Text: "Why.\n\nHow."}, {Text: "次に進みます。", Narration: true}, {Text: "More."}}}
	var b strings.Builder
	Client{ANSI: true, Interactive: true}.pastActivity(&b, log, true)
	if got := withoutSGR(b.String()); got != "💭 Thinking\n  │ Why.\n  │\n  │ How.\n  │\n  │ 次に進みます。\n  │\n  │ More.\n" || !strings.Contains(b.String(), "\x1b[2;4m次に進みます。") {
		t.Fatalf("%q", b.String())
	}
	b.Reset()
	Client{Verbose: true}.pastActivity(&b, log, true)
	if got := b.String(); got != "  thinking │ Why.\n  thinking │ How.\n  progress │ 次に進みます。\n  thinking │ More.\n" {
		t.Fatalf("%q", got)
	}
}
