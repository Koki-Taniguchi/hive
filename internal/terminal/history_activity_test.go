package terminal

import (
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestLegacyToolRunsKeepFailuresAndOrder(t *testing.T) {
	var log activity.Log
	for i, k := range "cmmcccccfccmccmmmccm" {
		item := activity.Item{Number: i + 1, Kind: activity.Command, State: activity.Completed}
		if k == 'm' {
			item.Kind = activity.MCP
		}
		if k == 'f' {
			item.State = activity.Failed
			item.ExitCode = new(1)
		}
		log.Items = append(log.Items, item)
	}
	c := Client{ANSI: true, Interactive: true}
	var b strings.Builder
	c.pastActivity(&b, log, true)
	got := plainSelection(b.String())
	if want := "#1–8 Command ×6 · MCP ×2  done\n● #9 Command  failed · exit 1\n#10–20 Command ×6 · MCP ×5  done\n"; got != want {
		t.Fatalf("%q", got)
	}
	c.Verbose = true
	b.Reset()
	c.pastActivity(&b, log, true)
	if strings.Count(b.String(), "\n") != 20 {
		t.Fatal(b.String())
	}
}

func TestHistoryShowsOnlyDerivedSubjects(t *testing.T) {
	var tr activity.Trace
	tr.StartNamed("x", activity.Command, "Bash", "git diff -- extra-arg")
	tr.End("x", activity.Command, activity.Completed, new(0), "", "private output")
	tr.EndNamed("y", activity.MCP, "mcp__hive__thread_read", activity.Completed, nil, "private", "private")
	tr.EndNamed("z", activity.Edit, "Edit", activity.Failed, nil, "dir/main.go", "private")
	log := tr.Close()
	for _, c := range []Client{{ANSI: true, Interactive: true}, {NoColor: true, Activity: "all"}, {Verbose: true}} {
		var b strings.Builder
		c.pastActivity(&b, log, true)
		got := plainSelection(b.String())
		for _, want := range []string{"Bash", "git diff", "hive · thread_read (MCP)", "main.go", "failed"} {
			if !strings.Contains(got, want) || strings.Contains(got, "private") {
				t.Fatal(want, got)
			}
		}
		// /context (show=false) stays compact even if Scripts is populated.
		withScript := log.Clone()
		withScript.Scripts = map[int]string{1: "git diff -- extra-arg"}
		b.Reset()
		c.pastActivity(&b, withScript, false)
		if got := plainSelection(b.String()); !strings.Contains(got, "git diff") || strings.Contains(got, "extra-arg") || strings.Contains(got, "private") {
			t.Fatalf("/context leaked script or private data: %s", got)
		}
	}
	for _, mode := range []string{"none", "final", "failures"} {
		var b strings.Builder
		Client{Activity: mode}.pastActivity(&b, log, true)
		if strings.Contains(b.String(), "git diff") || strings.Contains(b.String(), "main.go") != (mode == "failures") {
			t.Fatal(b.String())
		}
	}
}

func TestHistoryScriptsThoughtsInterleavingAndModes(t *testing.T) {
	fail := 1
	multiScript := "for i in 1 2; do\r\n  echo \"$i\" \x1b[31mred\x1b[0m\r\n\r\ndone\r\n"
	wideScript := "go test -run " + strings.Repeat("LongTestName", 6)
	failScript := "set -eu\nfalse\n"

	log := activity.Log{
		Items: []activity.Item{
			{Number: 1, Kind: activity.Command, State: activity.Completed},
			{Number: 2, Kind: activity.Command, State: activity.Completed},
			{Number: 3, Kind: activity.Command, State: activity.Completed},
			{Number: 4, Kind: activity.Command, State: activity.Completed},
			{Number: 5, Kind: activity.Command, State: activity.Failed, ExitCode: &fail},
		},
		Headings: map[int]activity.Heading{
			1: {Tool: "Bash"},
			2: {Tool: "Bash", Subject: "go test"},
			3: {Tool: "Bash"},
			4: {Tool: "Bash"},
			5: {Tool: "Bash"},
		},
		Scripts: map[int]string{
			1: multiScript,
			2: wideScript,
			5: failScript,
		},
		Thoughts: []activity.Thought{
			{After: 0, Text: "initial plan\n\n  \nsecond intro line"},
			{After: 1, Text: "日本語の思考を狭い幅で折り返すテスト\x1b[31m!"},
			{After: 4, Text: "running final check"},
			{After: 5, Text: "summarising failure"},
		},
		Clipped: true,
	}

	// Verify Log.Clone isolates Scripts and Thoughts.
	cloned := log.Clone()
	cloned.Scripts[1] = "mutated"
	cloned.Thoughts[0].Text = "mutated"
	if log.Scripts[1] != multiScript || log.Thoughts[0].Text != "initial plan\n\n  \nsecond intro line" {
		t.Fatal("Log.Clone did not copy Scripts or Thoughts")
	}

	// Styled /history at narrow width 32: full scripts, interleaved thoughts, wrapped Japanese, clipped notice.
	const narrow = 32
	var b strings.Builder
	styled := Client{ANSI: true, Interactive: true, Width: func() int { return narrow }}
	styled.pastActivity(&b, log, true)
	if strings.Contains(b.String(), "\x1b[31mred") || strings.Contains(b.String(), "\x1b[31m!") {
		t.Fatalf("raw escape leaked in styled history: %q", b.String())
	}
	got := withoutSGR(b.String())

	// Check strict interleaving order across thoughts, scripts and collapsed anonymous calls.
	ordered := []string{
		"💭 Thinking\n  │ initial plan\n  │\n  │ second intro line\n",
		"● Bash\nfor i in 1 2; do\n  echo \"$i\" \ufffd[31mred\ufffd[0m\n\ndone\n  ⎿ done\n",
		"💭 Thinking\n  │ 日本語の思考を狭い幅で折り返\n  │ すテスト\ufffd[31m!\n",
		"● Bash\n" + wideScript + "\n  ⎿ done\n",
		"#3–4 Command ×2  done\n",
		"💭 Thinking\n  │ running final check\n",
		"● Bash\nset -eu\nfalse\n  ⎿ failed · exit 1\n",
		"💭 Thinking\n  │ summarising failure\n",
		"  history text limit reached; later scripts or reasoning are cut\n",
	}
	pos := 0
	for _, want := range ordered {
		idx := strings.Index(got[pos:], want)
		if idx < 0 {
			t.Fatalf("missing or out-of-order %q in styled history:\n%s", want, got)
		}
		pos += idx + len(want)
	}
	// Verify every thought row fits within narrow width.
	for row := range strings.SplitSeq(strings.TrimSuffix(got, "\n"), "\n") {
		if strings.HasPrefix(row, "💭") || strings.Contains(row, "日本語") || strings.Contains(row, "すテスト") {
			if w := lineinput.VisibleWidth(row); w > narrow {
				t.Fatalf("history thought row overflowed width %d (%d cells): %q", narrow, w, row)
			}
		}
	}

	// /thinking off in styled history hides thoughts but keeps full scripts and clipped notice.
	b.Reset()
	styledOff := Client{ANSI: true, Interactive: true, HideThinking: true, Width: func() int { return 80 }}
	styledOff.pastActivity(&b, log, true)
	gotOff := withoutSGR(b.String())
	if strings.Contains(gotOff, "💭") || strings.Contains(gotOff, "initial plan") || strings.Contains(gotOff, "summarising failure") {
		t.Fatalf("HideThinking should suppress thoughts in history:\n%s", gotOff)
	}
	if !strings.Contains(gotOff, "for i in 1 2; do") || !strings.Contains(gotOff, "history text limit reached") {
		t.Fatalf("HideThinking should keep scripts and clipped notice:\n%s", gotOff)
	}

	// Plain output (e.g. `hive thread show --verbose ID | less`) shows `  thinking │ <line>` and multi-line `#N │`.
	b.Reset()
	plain := Client{NoColor: true, Activity: "all"}
	plain.pastActivity(&b, log, true)
	gotPlain := b.String()
	for _, want := range []string{
		"  thinking │ initial plan\n",
		"  thinking │ second intro line\n",
		"  #1 Bash  done\n  #1 │ for i in 1 2; do\n  #1 │   echo \"$i\" \ufffd[31mred\ufffd[0m\n  #1 │ \n  #1 │ done\n",
		"  thinking │ 日本語の思考を狭い幅で折り返すテスト\ufffd[31m!\n",
		"  #2 Bash  done  " + wideScript + "\n",
		"#3–4 Command ×2  done\n",
		"  thinking │ running final check\n",
		"  #5 Bash  failed  exit=1\n  #5 │ set -eu\n  #5 │ false\n",
		"  thinking │ summarising failure\n",
		"  history text limit reached; later scripts or reasoning are cut\n",
	} {
		if !strings.Contains(gotPlain, want) {
			t.Fatalf("plain history missing %q:\n%s", want, gotPlain)
		}
	}
	if strings.Contains(gotPlain, "  thinking │ \n") || strings.Contains(gotPlain, "  thinking │   \n") {
		t.Fatalf("plain thought should skip blank lines:\n%s", gotPlain)
	}

	// Activity modes: failures shows failed script + clipped notice (no thoughts); none/final show nothing.
	for _, mode := range []string{"failures", "final", "none"} {
		b.Reset()
		Client{ANSI: true, Activity: mode}.pastActivity(&b, log, true)
		gotMode := withoutSGR(b.String())
		switch mode {
		case "failures":
			if !strings.Contains(gotMode, "  5 tool calls\n") || !strings.Contains(gotMode, "● Bash\nset -eu\nfalse\n  ⎿ failed · exit 1\n") || !strings.Contains(gotMode, "history text limit reached") {
				t.Fatalf("failures mode missing expected content:\n%s", gotMode)
			}
			if strings.Contains(gotMode, "for i in 1 2") || strings.Contains(gotMode, "initial plan") {
				t.Fatalf("failures mode leaked completed call or thought:\n%s", gotMode)
			}
		default:
			if gotMode != "" {
				t.Fatalf("%s mode should print nothing, got:\n%q", mode, gotMode)
			}
		}
	}

	// /context via renderTimeline stays compact: no scripts, no thoughts, no clipped notice, anonymous Bash collapses.
	var ctxOut strings.Builder
	turn := domain.Turn{
		Key:    "k1",
		Status: domain.Completed,
		Prompt: "run checks",
		Reply:  agent.Result{Text: "done", Activity: log},
	}
	turn.At.Thread = "t1"
	turn.At.Epoch = 1
	turn.At.Target.Provider = "claude"
	(Client{Out: &ctxOut, ANSI: true, Interactive: true}).renderTimeline(host.Context, &usecase.Timeline{
		Thread: domain.Thread{ID: "t1", Title: "T", Epoch: 1},
		Turns:  []domain.Turn{turn},
	}, nil)
	gotCtx := withoutSGR(ctxOut.String())
	if !strings.Contains(gotCtx, "● Bash(go test)  done") || !strings.Contains(gotCtx, "#3–4 Command ×2  done") {
		t.Fatalf("/context missing compact entries:\n%s", gotCtx)
	}
	for _, forbidden := range []string{"for i in 1 2", "LongTestName", "set -eu", "initial plan", "💭", "history text limit reached"} {
		if strings.Contains(gotCtx, forbidden) {
			t.Fatalf("/context leaked %q:\n%s", forbidden, gotCtx)
		}
	}
}

func TestHistoryReasoningOnlyTurnAndThoughtBoundaryCollapse(t *testing.T) {
	// Reasoning-only turn (no tool calls) still renders thoughts in /history, both styled and plain.
	onlyThoughts := activity.Log{
		Thoughts: []activity.Thought{
			{After: 0, Text: "thinking without tools\n\nsecond line"},
			{After: 2, Text: "trailing thought"},
		},
		Clipped: true,
	}
	var b strings.Builder
	Client{ANSI: true, Interactive: true}.pastActivity(&b, onlyThoughts, true)
	got := withoutSGR(b.String())
	want := "💭 Thinking\n  │ thinking without tools\n  │\n  │ second line\n  │\n  │ trailing thought\n  history text limit reached; later scripts or reasoning are cut\n"
	if got != want {
		t.Fatalf("styled reasoning-only got:\n%q\nwant:\n%q", got, want)
	}

	b.Reset()
	Client{Verbose: true}.pastActivity(&b, onlyThoughts, true)
	wantPlain := "  thinking │ thinking without tools\n  thinking │ second line\n  thinking │ trailing thought\n  history text limit reached; later scripts or reasoning are cut\n"
	if b.String() != wantPlain {
		t.Fatalf("plain reasoning-only got:\n%q\nwant:\n%q", b.String(), wantPlain)
	}

	// In failures mode with no items, Clipped still prints notice without "0 tool calls".
	b.Reset()
	Client{Activity: "failures"}.pastActivity(&b, onlyThoughts, true)
	if b.String() != "  history text limit reached; later scripts or reasoning are cut\n" {
		t.Fatalf("failures clipped reasoning-only got %q", b.String())
	}

	// /context prints nothing for a reasoning-only turn.
	b.Reset()
	Client{ANSI: true, Interactive: true}.pastActivity(&b, onlyThoughts, false)
	if b.Len() != 0 {
		t.Fatalf("/context should hide reasoning-only turn, got %q", b.String())
	}

	// Anonymous commands with Tool="Bash" collapse in /context, and in /history never collapse across a thought.
	anon := activity.Log{
		Items: []activity.Item{
			{Number: 1, Kind: activity.Command, State: activity.Completed},
			{Number: 2, Kind: activity.Command, State: activity.Completed},
			{Number: 3, Kind: activity.Command, State: activity.Completed},
			{Number: 4, Kind: activity.Command, State: activity.Completed},
		},
		Headings: map[int]activity.Heading{
			1: {Tool: "Bash"},
			2: {Tool: "Bash"},
			3: {Tool: "Bash"},
			4: {Tool: "Bash"},
		},
		Thoughts: []activity.Thought{
			{After: 1, Text: "after one"},
			{After: 3, Text: "after three"},
		},
	}
	b.Reset()
	Client{ANSI: true, Interactive: true}.pastActivity(&b, anon, true)
	wantSplit := "● Bash  done\n\n💭 Thinking\n  │ after one\n#2–3 Command ×2  done\n\n💭 Thinking\n  │ after three\n● Bash  done\n"
	if got := withoutSGR(b.String()); got != wantSplit {
		t.Fatalf("history collapse across thoughts got:\n%q\nwant:\n%q", got, wantSplit)
	}
	b.Reset()
	Client{ANSI: true, Interactive: true}.pastActivity(&b, anon, false)
	if got := withoutSGR(b.String()); got != "#1–4 Command ×4  done\n" {
		t.Fatalf("/context should collapse all anonymous Bash commands, got:\n%q", got)
	}
}
