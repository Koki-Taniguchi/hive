package terminal

import (
	"context"
	"errors"
	"io"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

var sgr = regexp.MustCompile("\033\\[[0-9;]*m")

// withoutSGR keeps the layout of styled output and drops only its colors.
func withoutSGR(s string) string { return sgr.ReplaceAllString(s, "") }

func TestToolTreeHangsResultsUnderTheirCall(t *testing.T) {
	c := Client{ANSI: true, Verbose: true}
	code, zero := 2, 0
	var b strings.Builder
	last := 0
	for _, e := range []activity.Event{
		{Item: activity.Item{Number: 1, Kind: activity.Command, State: activity.Running}, Input: "go test\n./...\x1b"},
		{Item: activity.Item{Number: 1, Kind: activity.Command, State: activity.Running}, Output: "ok\nFAIL\n", Delta: true},
		{Item: activity.Item{Number: 1, Kind: activity.Command, State: activity.Failed, ExitCode: &code}, Truncated: true},
		{Item: activity.Item{Number: 2, Kind: activity.Read, State: activity.Running}, Input: strings.Repeat("長", 40)},
		{Item: activity.Item{Number: 3, Kind: activity.Search, State: activity.Running}},
		{Item: activity.Item{Number: 3, Kind: activity.Search, State: activity.Completed}},
		{Item: activity.Item{Number: 2, Kind: activity.Read, State: activity.Running}, Output: "late", Delta: true},
		{Item: activity.Item{Number: 4, Kind: activity.Command, State: activity.Completed, ExitCode: &zero}},
		{Item: activity.Item{Number: 2, Kind: activity.Read, State: activity.Unknown}},
	} {
		c.progressAt(&b, e, &last)
	}
	want := "● Command\n" +
		"go test\n./...�\n" +
		"  │ ok\n  │ FAIL\n" +
		"  │ output truncated\n" +
		"  ⎿ failed · exit 2\n" +
		"● Read\n" +
		"  │ " + strings.Repeat("長", 40) + "\n" +
		"● Search\n" +
		"  ⎿ done\n" +
		"● Read\n  │ late\n" +
		"● Command  done\n" +
		"● Read  unknown\n"
	if got := withoutSGR(b.String()); got != want || last != 0 {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	if !strings.Contains(b.String(), "\033[32m●\033[0m \033[1mCommand\033[0m  \033[32mdone") || !strings.Contains(b.String(), "\033[36m●") {
		t.Fatal(b.String())
	}
}

func TestToolTreeKeepsFiltersAndHidesInputWithoutVerbose(t *testing.T) {
	failed := activity.Event{Item: activity.Item{Number: 5, Kind: activity.Edit, State: activity.Failed}, Input: "private", Output: "private", Truncated: true}
	for _, tc := range []struct {
		mode string
		e    activity.Event
		want string
	}{
		{"", failed, "● Edit  failed\n"},
		{"none", failed, ""},
		{"", activity.Event{Item: activity.Item{Number: 5, Kind: activity.Edit, State: activity.Running}}, ""},
		{"all", activity.Event{Item: activity.Item{Number: 5, Kind: activity.Edit, State: activity.Declined}}, "● Edit  declined\n"},
	} {
		var b strings.Builder
		(Client{ANSI: true, Activity: tc.mode}).progress(&b, tc.e)
		if got := withoutSGR(b.String()); got != tc.want {
			t.Errorf("%q got %q want %q", tc.mode, got, tc.want)
		}
	}
}

func TestRichCallHidesStartAndResetsAdjacency(t *testing.T) {
	item := activity.Item{Number: 1, Kind: activity.Command, State: activity.Running}
	done := item
	done.State = activity.Completed
	api := fakeAPI(func(ctx context.Context, _ host.Request, h host.Events) (host.Response, error) {
		h.Started("thread", "key")
		h.Activity(activity.Event{Item: item})
		h.Text("text")
		h.Activity(activity.Event{Item: done})
		h.Activity(activity.Event{Item: item})
		h.Confirm(ctx, agent.Approval{})
		h.Activity(activity.Event{Item: done})
		h.Activity(activity.Event{Item: item})
		h.Input(ctx, agent.Question{})
		h.Activity(activity.Event{Item: done})
		return host.Response{}, context.Canceled
	})
	hooks := &host.Events{Confirm: func(context.Context, agent.Approval) agent.Decision { return agent.Decision{} }, Input: func(context.Context, agent.Question) []string { return nil }}
	var out, logs strings.Builder
	c := Client{API: api, ANSI: true, Activity: "all", Out: &out, Err: &logs}
	if _, err := c.call(t.Context(), host.Request{Op: host.Send}, false, hooks); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	got := withoutSGR(logs.String())
	if strings.Contains(got, "開始") || strings.Contains(got, "request=") || strings.Count(got, "● Command  done") != 3 || strings.Contains(got, "⎿") {
		t.Fatal(got)
	}
}

// Parallel calls in the default interactive view must each say what they
// did and which agent ran them, without dumping raw command output.
func TestInteractiveToolLinesShowArgumentAndAgent(t *testing.T) {
	failed := 1
	var details []bool
	api := fakeAPI(func(_ context.Context, q host.Request, h host.Events) (host.Response, error) {
		details = append(details, h.Details)
		if q.Detach {
			return host.Response{}, context.Canceled
		}
		search := activity.Item{Number: 1, Kind: activity.Search, State: activity.Running}
		search2 := activity.Item{Number: 2, Kind: activity.Search, State: activity.Running}
		bash := activity.Item{Number: 3, Kind: activity.Command, State: activity.Running}
		h.Activity(activity.Event{Item: search, Tool: "WebSearch", Input: "world news December 18 2026"})
		h.Activity(activity.Event{Item: search2, Tool: "WebSearch", Input: "日銀 利上げ"})
		h.Activity(activity.Event{Item: bash, Tool: "Bash", Input: "go test ./..."})
		h.Activity(activity.Event{Item: bash, Tool: "Bash", Output: "ok raw-delta\n", Delta: true})
		search.State, search2.State = activity.Completed, activity.Completed
		h.Activity(activity.Event{Item: search, Tool: "WebSearch"})
		h.Activity(activity.Event{Item: search2, Tool: "WebSearch"})
		bash.State, bash.ExitCode = activity.Failed, &failed
		h.Activity(activity.Event{Item: bash, Tool: "Bash", Output: "FAIL raw-output\n", Truncated: true})
		// A delegated child keeps its own agent and also gets its argument back.
		h.Activity(activity.Event{Item: activity.Item{Number: 10004, Kind: activity.Delegate, State: activity.Running}, Input: "codex/gpt-5 · 調査"})
		h.Activity(activity.Event{Parent: 10004, Agent: "codex/gpt-5", Item: activity.Item{Number: 10004001, Kind: activity.Read, State: activity.Running}, Input: "main.go"})
		h.Activity(activity.Event{Parent: 10004, Agent: "codex/gpt-5", Item: activity.Item{Number: 10004002, Kind: activity.Command, State: activity.Running}, Input: "make"})
		h.Activity(activity.Event{Parent: 10004, Agent: "codex/gpt-5", Item: activity.Item{Number: 10004001, Kind: activity.Read, State: activity.Completed}})
		return host.Response{}, context.Canceled
	})
	var out, logs strings.Builder
	c := Client{API: api, ANSI: true, Interactive: true, Out: &out, Err: &logs}
	if _, err := c.call(t.Context(), host.Request{Op: host.Send, Submit: usecase.Submit{Provider: "claude", Model: "opus"}}, false, nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := c.call(t.Context(), host.Request{Op: host.Send, Detach: true}, false, nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if len(details) != 2 || !details[0] || details[1] {
		t.Fatalf("Details per call = %v, want [true false]", details)
	}
	got := withoutSGR(logs.String())
	for _, want := range []string{
		"● Web Search(world news December 18 2026) · claude/opus\n",
		"● Web Search(日銀 利上げ) · claude/opus\n",
		"● Bash(go test ./...) · claude/opus\n",
		"● Web Search(world news December 18 2026)  done · claude/opus\n",
		"● Web Search(日銀 利上げ)  done · claude/opus\n",
		"● Bash(go test ./...)  failed · exit 1 · claude/opus\n",
		"● Delegate(codex/gpt-5 · 調査) · claude/opus\n",
		"  ├─ ● Read(main.go)\n",
		"  ├─ ● Read(main.go)  done\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "raw-delta") || strings.Contains(got, "raw-output") || strings.Contains(got, "output truncated") {
		t.Fatalf("raw command output leaked without verbose:\n%s", got)
	}
	if !strings.Contains(logs.String(), "\033[2m · claude/opus\033[0m") {
		t.Fatalf("agent is not dim: %q", logs.String())
	}

	// A target without a model names just the provider; none names nothing.
	for _, tc := range []struct {
		submit usecase.Submit
		want   string
	}{
		{usecase.Submit{Provider: "codex"}, "● Read(a.go)  done · codex\n"},
		{usecase.Submit{}, "● Read(a.go)  done\n"},
	} {
		var logs strings.Builder
		c := Client{ANSI: true, Interactive: true, Out: io.Discard, Err: &logs, API: fakeAPI(func(_ context.Context, _ host.Request, h host.Events) (host.Response, error) {
			h.Activity(activity.Event{Item: activity.Item{Number: 1, Kind: activity.Read, State: activity.Completed}, Input: "a.go"})
			return host.Response{}, context.Canceled
		})}
		if _, err := c.call(t.Context(), host.Request{Op: host.Send, Submit: tc.submit}, false, nil); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if got := withoutSGR(logs.String()); !strings.Contains(got, tc.want) {
			t.Errorf("missing %q in %q", tc.want, got)
		}
	}
}

func TestApprovalCardShowsEveryParameter(t *testing.T) {
	for _, tc := range []struct {
		name string
		a    agent.Approval
		want string
	}{
		{"claude json", agent.Approval{Action: "claude WebSearch", Details: `{"query":"hive TUI","allowed_domains":["a.dev"],"prompt":"line1\nline2","max_uses":3,"blocked":"x\u001b"}`},
			"● Web Search(hive TUI)  approval required · claude\n  │ allowed_domains: [\"a.dev\"]\n  │ blocked: x�\n  │ max_uses: 3\n  │ prompt:\n  │   line1\n  │   line2\n"},
		{"multiline primary", agent.Approval{Action: "claude Bash", Details: `{"command":"a\nb","description":"two"}`},
			"● Bash  approval required · claude\n  │ command:\n  │   a\n  │   b\n  │ description: two\n"},
		{"mcp", agent.Approval{Action: "claude mcp__github__create_issue", Details: `{"title":"t"}`},
			"● github · create_issue (MCP)  approval required · claude\n  │ title: t\n"},
		{"not json", agent.Approval{Action: "agy Run command", Details: "ls\n-la"},
			"● Run command  approval required · agy\n  │ ls\n  │ -la\n"},
		{"json null", agent.Approval{Action: "agy Tool", Details: "null"},
			"● Tool  approval required · agy\n  │ null\n"},
		{"no details", agent.Approval{Action: "bash"},
			"● bash  approval required\n"},
		{"codex command", agent.Approval{Action: "codex command", Details: "/repo\ngo test ./..."},
			"● Command(go test ./...)  approval required · codex\n  │ cwd /repo\n"},
		{"codex script", agent.Approval{Action: "codex command", Details: "/repo\nset -e\nmake"},
			"● Command  approval required · codex\n  │ set -e\n  │ make\n  │ cwd /repo\n"},
		{"file change", agent.Approval{Action: agent.FileChangeAction, Details: "+a\n-b"},
			"● Edit  approval required · codex\n  │ +a\n  │ -b\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var errOut strings.Builder
			c := Client{ANSI: true, Err: &errOut}
			if dec := c.review(t.Context(), answers(t, "yes"), tc.a); !dec.Allow {
				t.Fatal(dec)
			}
			got := withoutSGR(errOut.String())
			want := "\n" + tc.want + `Type "yes" to allow once > `
			if tc.a.Feedback {
				t.Fatal("unexpected feedback")
			}
			if got != want {
				t.Fatalf("got\n%q\nwant\n%q", got, want)
			}
		})
	}
}

func TestApprovalDecisionHangsUnderCard(t *testing.T) {
	var errOut strings.Builder
	c := Client{ANSI: true, Err: &errOut, Raw: func() (func(), error) { return func() {}, nil }}
	a := agent.Approval{Run: "r1", Action: "claude Read", Details: `{"file_path":"/a"}`, Feedback: true}
	if dec := c.review(t.Context(), lineinput.New(strings.NewReader("y"), io.Discard), a); !dec.Allow {
		t.Fatal(dec)
	}
	got := withoutSGR(errOut.String())
	if !strings.HasPrefix(got, "\n● Read(/a)  approval required · claude\n") || !strings.HasSuffix(got, "  ⎿ ✓ Allowed\n") {
		t.Fatalf("%q", got)
	}
}

func TestTurnSummaryIsOneQuietLine(t *testing.T) {
	start := time.Unix(1_000, 0)
	for _, tc := range []struct {
		name   string
		edit   func(*domain.Turn)
		replay bool
		want   string
	}{
		{"plain", func(*domain.Turn) {}, false, "● pi"},
		{"full", func(v *domain.Turn) {
			v.At.Target.Model = "opus"
			v.Started, v.Ended = start, start.Add(12*time.Second)
			v.Reply.Usage.Tokens = new(int64(705))
		}, false, "● pi/opus · 12s · 705 tokens"},
		// A provider-default turn names the model that actually ran.
		{"resolved model", func(v *domain.Turn) {
			v.Reply.Usage.Model = "claude-opus-4-7"
			v.Started, v.Ended = start, start.Add(59*time.Second)
			v.Reply.Usage.Tokens = new(int64(177_300))
		}, false, "● pi/claude-opus-4-7 · 59s · 177.3k tokens"},
		// Resolved full model ID reported by provider replaces short alias so exact version is visible.
		{"resolved full model wins over alias", func(v *domain.Turn) {
			v.At.Target.Model = "opus"
			v.Reply.Usage.Model = "claude-opus-4-7"
		}, false, "● pi/claude-opus-4-7"},
		{"notes", func(v *domain.Turn) {
			v.Status, v.Plan, v.At.Permission = domain.Failed, true, policy.Auto
			v.Started, v.Ended = start, start.Add(125*time.Second)
			v.Reply.Usage.Tokens = new(int64(12_345))
		}, true, "● pi · failed · plan · auto · replay · 2m05s · 12.3k tokens"},
		{"default permission and no end", func(v *domain.Turn) {
			v.At.Permission = policy.Default
			v.Started = start
		}, false, "● pi"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, stderr strings.Builder
			turn := displayedTurn()
			tc.edit(&turn)
			c := Client{ANSI: true, Out: &out, Err: &stderr, Activity: "final"}
			c.renderTurn(&usecase.Outcome{Turn: turn, Replayed: tc.replay}, "")
			if got := withoutSGR(stderr.String()); !strings.HasPrefix(got, "\n"+tc.want+"\n") {
				t.Fatalf("got %q want %q", got, tc.want)
			}
		})
	}
	var out, stderr strings.Builder
	c := Client{ANSI: true, Out: &out, Err: &stderr}
	turn := displayedTurn()
	turn.Reply.Text = "確定"
	c.renderTurn(&usecase.Outcome{Turn: turn}, "途中")
	if got := withoutSGR(out.String()); !strings.HasPrefix(got, "── Final response ──\n") || !strings.Contains(stderr.String(), "\033[32m●") {
		t.Fatal(got, stderr.String())
	}
}

func TestTurnElapsedAndTokenCount(t *testing.T) {
	for d, want := range map[time.Duration]string{
		400 * time.Millisecond: "0s", 59 * time.Second: "59s", time.Minute: "1m00s",
		59*time.Minute + 59*time.Second: "59m59s", time.Hour: "1h00m", 3*time.Hour + 7*time.Minute: "3h07m",
	} {
		if got := turnElapsed(d); got != want {
			t.Errorf("%v got %q want %q", d, got, want)
		}
	}
	for n, want := range map[int64]string{0: "0", 999: "999", 1000: "1.0k", 999_949: "999.9k", 999_950: "1.0M", 2_500_000: "2.5M"} {
		if got := tokenCount(n); got != want {
			t.Errorf("%d got %q want %q", n, got, want)
		}
	}
}

func TestBannerFramesTargetAndDirectory(t *testing.T) {
	st := (Client{ANSI: true}).style()
	got := withoutSGR(st.banner("/repo", "codex", 80))
	want := "╭" + strings.Repeat("─", 50) + "╮\n" +
		"│ ✻ hive" + strings.Repeat(" ", 42) + " │\n" +
		"│ " + strings.Repeat(" ", 48) + " │\n" +
		"│   codex" + strings.Repeat(" ", 41) + " │\n" +
		"│   /repo" + strings.Repeat(" ", 41) + " │\n" +
		"│ " + strings.Repeat(" ", 48) + " │\n" +
		"│   /help for commands · @ to mention or delegate  │\n" +
		"╰" + strings.Repeat("─", 50) + "╯\n"
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	long := withoutSGR(st.banner("/"+strings.Repeat("d", 100)+"\x1b", "claude/opus", 40))
	for row := range strings.SplitSeq(strings.TrimSuffix(long, "\n"), "\n") {
		if w := lineinput.VisibleWidth(row); w != 40 {
			t.Fatalf("row width %d: %q", w, row)
		}
	}
	if !strings.Contains(long, "│   /"+strings.Repeat("d", 32)+"… │") || strings.Contains(long, "\x1b") {
		t.Fatal(long)
	}
}

func TestUserTurnShadesEachLine(t *testing.T) {
	on := (Client{ANSI: true}).style()
	if got := on.userTurn("hello\nworld\x1b"); got != "\033[48;5;236;38;5;255m › hello \033[0m\n\033[48;5;236;38;5;255m   world� \033[0m\n" {
		t.Fatalf("%q", got)
	}
	if got := (style{}).userTurn("a\nb"); got != "› a\n  b\n" {
		t.Fatalf("%q", got)
	}
}

func TestLayoutWidthRespectsNarrowPanes(t *testing.T) {
	for _, tc := range []struct {
		width func() int
		want  int
	}{{nil, 80}, {func() int { return 0 }, 80}, {func() int { return 39 }, 39}, {func() int { return 40 }, 40}, {func() int { return 132 }, 132}} {
		if got := (Client{Width: tc.width}).width(); got != tc.want {
			t.Errorf("got %d want %d", got, tc.want)
		}
	}
}

func TestSubagentDelegateTreeAndSpinnerCount(t *testing.T) {
	exitCode := 1
	api := fakeAPI(func(_ context.Context, _ host.Request, h host.Events) (host.Response, error) {
		h.Text("Checking repository state first.")
		h.Thinking("**Checking** `git status`\nInspecting recent commits")
		h.Thinking(strings.Repeat("x", 1100) + "\nReviewing final diff")
		h.Activity(activity.Event{Item: activity.Item{Number: 1, Kind: activity.Command, State: activity.Running}})
		h.Activity(activity.Event{Item: activity.Item{Number: 1, Kind: activity.Command, State: activity.Completed}})
		h.Activity(activity.Event{Item: activity.Item{Number: 10001, Kind: activity.Delegate, State: activity.Running}, Input: "claude/opus [high] · テスト実装"})
		h.Activity(activity.Event{Parent: 10001, Agent: "claude/opus", Item: activity.Item{Number: 10001001, Kind: activity.Read, State: activity.Running}, Input: "main.go"})
		h.Activity(activity.Event{Parent: 10001, Agent: "claude/opus", Item: activity.Item{Number: 10001001, Kind: activity.Read, State: activity.Completed}})
		h.Activity(activity.Event{Item: activity.Item{Number: 10002, Kind: activity.Delegate, State: activity.Running}, Input: "agy/gemini-4-hydrogen-low [low] · 仕様調査"})
		h.Activity(activity.Event{Parent: 10001, Agent: "claude/opus", Item: activity.Item{Number: 10001002, Kind: activity.Command, State: activity.Failed, ExitCode: &exitCode}, Input: "go test"})
		h.Activity(activity.Event{Item: activity.Item{Number: 10002, Kind: activity.Delegate, State: activity.Completed}, Input: "agy/gemini-4-hydrogen-low [low] · 仕様調査"})
		h.Activity(activity.Event{Item: activity.Item{Number: 10001, Kind: activity.Delegate, State: activity.Completed}, Input: "claude/opus [high] · テスト実装"})
		h.Activity(activity.Event{Item: activity.Item{Number: 2, Kind: activity.Search, State: activity.Running}, Tool: "WebSearch"})
		h.Activity(activity.Event{Item: activity.Item{Number: 3, Kind: activity.MCP, State: activity.Running}, Tool: "mcp__github__create_issue"})
		h.Activity(activity.Event{Item: activity.Item{Number: 2, Kind: activity.Search, State: activity.Completed}, Tool: "WebSearch"})
		h.Activity(activity.Event{Item: activity.Item{Number: 3, Kind: activity.MCP, State: activity.Completed}, Tool: "mcp__github__create_issue"})
		h.Text("All done.\n")
		return host.Response{}, context.Canceled
	})
	var out, logs strings.Builder
	// Interactive styled terminal defaults to activityMode() == "all".
	c := Client{API: api, ANSI: true, Interactive: true, Verbose: true, Out: &out, Err: &logs}
	if _, err := c.call(t.Context(), host.Request{Op: host.Send}, false, nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	got := withoutSGR(logs.String())
	for _, want := range []string{
		"● Command",
		"● Delegate(claude/opus [high] · テスト実装)",
		"  ├─ ● Read(main.go)",
		"  │  ⎿ done",
		"● Delegate(agy/gemini-4-hydrogen-low [low] · 仕様調査)",
		"  ├─ ● claude/opus · Command(go test)  failed · exit 1",
		"  ⎿ done",
		"2 agents",
		"1 agent · 1 done",
		"Running command",
		"Delegating",
		"Thinking",
		"Responding",
		"● Web Search",
		"● github · create_issue (MCP)",
		"Running github · create_issue (MCP)",
		"Searching",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in:\n%s", want, got)
		}
	}
	// Pre-tool partial text was flushed, followed by a dim divider before post-tool text.
	plainOut := withoutSGR(out.String())
	if !strings.Contains(plainOut, "Checking repository state first.\n\n────────────────────") || !strings.Contains(plainOut, "\n\nAll done.\n") {
		t.Fatalf("unexpected stdout with divider: %q", plainOut)
	}
	if !strings.Contains(got, "Inspecting recent commits") || !strings.Contains(got, "Reviewing final diff") {
		t.Fatalf("missing live thinking snippet in spinner output:\n%s", got)
	}
	// Non-streamed turn with tool activity also emits divider before final response.
	var nonStreamOut, nonStreamErr strings.Builder
	cNS := Client{
		ANSI: true, Interactive: true, Out: &nonStreamOut, Err: &nonStreamErr,
		API: fakeAPI(func(_ context.Context, q host.Request, h host.Events) (host.Response, error) {
			h.Activity(activity.Event{Item: activity.Item{Number: 1, Kind: activity.Search, State: activity.Completed}, Tool: "WebSearch"})
			return answerFor(q, domain.Turn{Status: domain.Completed, Reply: agent.Result{Text: "Final answer"}}), nil
		}),
	}
	if _, err := cNS.call(t.Context(), host.Request{Op: host.Send, Submit: usecase.Submit{Key: "k1"}}, false, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(withoutSGR(nonStreamOut.String()), "────────────────────") {
		t.Fatalf("expected divider before non-streamed reply: %q", nonStreamOut.String())
	}
	if latestThoughtSnippet("   \n  ", 40) != "" {
		t.Fatal("blank thought should produce empty snippet")
	}
	// Verify all phaseVerb branches and interactive activityMode default + override.
	for k, want := range map[activity.Kind]string{
		activity.Command: "Running command", activity.Read: "Reading", activity.Edit: "Editing",
		activity.Search: "Searching", activity.MCP: "Calling MCP", activity.Delegate: "Delegating", activity.Other: "Working",
	} {
		if got := phaseVerb(k); got != want {
			t.Errorf("phaseVerb(%q) = %q, want %q", k, got, want)
		}
	}
	if (Client{Interactive: true, ANSI: true}).activityMode() != "all" {
		t.Fatal("interactive styled client should default to activityMode all")
	}
	if (Client{Interactive: true, ANSI: true, Activity: "failures"}).activityMode() != "failures" {
		t.Fatal("explicit Activity=failures should override interactive default")
	}
	// Nil spinner setPhase and addThought are safe no-ops.
	var nilSpin *spinner
	nilSpin.setPhase("Thinking", "")
	nilSpin.addThought("hello")
}
