package terminal

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func wrapLinesForSelection(rendered string, width int) []selectionRow {
	var f selectionFilter
	cleaned := f.clean(rendered, true)
	var rows []selectionRow
	for line := range strings.SplitSeq(strings.TrimSuffix(cleaned, "\n"), "\n") {
		rows = wrapSelection(rows, line, width)
	}
	return rows
}

func rowRangeByMarkers(t *testing.T, rows []selectionRow, after, before string) (int, int) {
	t.Helper()
	start := -1
	for i, r := range rows {
		if start < 0 && strings.Contains(r.text, after) {
			start = i + 1
			continue
		}
		if start >= 0 && strings.Contains(r.text, before) {
			return start, i - 1
		}
	}
	t.Fatalf("markers %q .. %q not found in rows: %+v", after, before, rows)
	return 0, 0
}

func TestMarkdownCodeBlockCopyable(t *testing.T) {
	const width = 36
	longLine := "  curl -sS https://example.com/api/v1/items --header 'Accept: application/json'"
	doc := strings.Join([]string{
		"| ColA | ColB |",
		"| --- | --- |",
		"| a | b |",
		"",
		"```sh",
		"# script header",
		"for i in 1 2; do",
		"  echo \"$i │ keep\" \x1b[31mred\x1b[0m",
		"",
		"│ literal-bar",
		longLine,
		"done",
		"```",
		"",
		"```sh echo \"│ inline\"```",
		"",
		"```diff",
		"+added",
		"-removed",
		"```",
	}, "\n")

	c := Client{ANSI: true, Width: func() int { return width }}
	got := c.renderMarkdown(doc)

	// Raw escapes must stay neutralized, while syntax highlighting and the language label remain.
	if strings.Contains(got, "\x1b[31mred") {
		t.Fatalf("raw escape leaked in code block: %q", got)
	}
	for _, want := range []string{
		"┌", "│", "┘", // table border preserved
		"\n\n\033[2msh\033[0m\n",
		"\033[2m# script header\033[0m",
		"\033[35mfor\033[0m",
		"\033[32m\"$i │ keep\"\033[0m",
		"\033[32m+added\033[0m",
		"\033[31m-removed\033[0m",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing styled element %q in:\n%q", want, got)
		}
	}

	// Native copy (ANSI-stripped terminal lines) must have no synthetic "│ " prefix on code body lines.
	plain := withoutSGR(got)
	wantBlock := strings.Join([]string{
		"# script header",
		"for i in 1 2; do",
		"  echo \"$i │ keep\" \ufffd[31mred\ufffd[0m",
		"",
		"│ literal-bar",
		longLine,
		"done",
	}, "\n")
	if !strings.Contains(plain, "\n"+wantBlock+"\n\nsh\n") {
		t.Fatalf("native markdown code block had stray prefix or lost structure:\n%s", plain)
	}
	if !strings.Contains(plain, "\necho \"│ inline\"\n\ndiff\n") {
		t.Fatalf("inline fence code line had stray prefix:\n%s", plain)
	}
	if !strings.HasSuffix(plain, "\ndiff\n+added\n-removed") {
		t.Fatalf("diff code block had stray prefix:\n%s", plain)
	}

	// Mouse selection via wrapSelection / selectedText reproduces exact indentation,
	// blank line, literal │, and soft-wrapped long line without "│ ".
	rows := wrapLinesForSelection(got, width)
	// The next block starts with a blank line and its label.
	start, end := rowRangeByMarkers(t, rows, "sh", "│ inline")
	end -= 2
	if end-start < 7 {
		t.Fatalf("expected long code line to soft-wrap at width %d, got rows %d..%d: %+v", width, start, end, rows[start:end+1])
	}
	selected := selectedText(rows, width, screenPoint{0, start}, screenPoint{width - 1, end})
	if selected != wantBlock {
		t.Fatalf("selectedText markdown code mismatch:\ngot:\n%q\nwant:\n%q", selected, wantBlock)
	}

	// Streaming chunk-by-chunk matches renderMarkdown.
	var streamed bytes.Buffer
	ms := newMarkdownStream(&streamed, style{on: true}, func() int { return width })
	for i := range len(doc) {
		ms.Write(doc[i : i+1])
	}
	ms.Flush()
	if strings.TrimSuffix(streamed.String(), "\n") != got {
		t.Fatalf("streamed markdown differs from renderMarkdown")
	}
}

func TestQuoteCopiesAsMarkdownWithoutWrapBreaks(t *testing.T) {
	const width = 30
	long := "> " + strings.Repeat("長い引用は画面の幅で折り返します。", 5)
	doc := "> 見出し\n>\n" + long + "\n>> nested"
	want := "> 見出し\n>\n" + long + "\n> > nested"

	c := Client{ANSI: true, Width: func() int { return width }}
	rows := wrapLinesForSelection(c.renderMarkdown(doc), width)
	if len(rows) <= 4 {
		t.Fatalf("expected the long quote to soft-wrap: %+v", rows)
	}
	if got := selectedText(rows, width, screenPoint{0, 0}, screenPoint{width - 1, len(rows) - 1}); got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestActivityCommandInputCopyableParentAndNested(t *testing.T) {
	const width = 36
	parentMulti := "for i in 1 2; do\n  echo \"$i │ keep\" \x1b[31mred\x1b[0m\n\n│ bar-start\ndone\n"
	parentWide := "go test -v ./internal/terminal -run TestVeryLongCommandNameThatWraps"
	nestedMulti := "set -eu\n  printf '%s\\n' 'a │ b'\n\n│ nested-bar\n"
	nestedWide := "git status --short --branch --untracked-files=all --ignored=matching"

	var b strings.Builder
	c := Client{ANSI: true, Interactive: true, Width: func() int { return width }}
	last := 0
	seen := map[int]bool{}

	// Parent multi-line command (running -> completed).
	c.progressWith(&b, activity.Event{
		Item: activity.Item{Number: 1, Kind: activity.Command, State: activity.Running},
		Tool: "Bash", Input: parentMulti, Agent: "claude/opus",
	}, &last, seen)
	c.progressWith(&b, activity.Event{
		Item: activity.Item{Number: 1, Kind: activity.Command, State: activity.Completed},
		Tool: "Bash", Agent: "claude/opus",
	}, &last, seen)

	// Parent long single-line command (standalone completion).
	c.progressWith(&b, activity.Event{
		Item: activity.Item{Number: 2, Kind: activity.Command, State: activity.Completed},
		Tool: "Bash", Input: parentWide, Agent: "claude/opus",
	}, &last, seen)

	// Delegated parent with nested multi-line and long single-line commands.
	c.progressWith(&b, activity.Event{
		Item:  activity.Item{Number: 10003, Kind: activity.Delegate, State: activity.Running},
		Input: "codex · check",
	}, &last, seen)
	c.progressWith(&b, activity.Event{
		Parent: 10003, Agent: "codex",
		Item: activity.Item{Number: 10003001, Kind: activity.Command, State: activity.Running},
		Tool: "Bash", Input: nestedMulti,
	}, &last, seen)
	c.progressWith(&b, activity.Event{
		Parent: 10003, Agent: "codex",
		Item: activity.Item{Number: 10003001, Kind: activity.Command, State: activity.Completed},
		Tool: "Bash",
	}, &last, seen)
	c.progressWith(&b, activity.Event{
		Parent: 10003, Agent: "codex",
		Item: activity.Item{Number: 10003002, Kind: activity.Command, State: activity.Completed},
		Tool: "Bash", Input: nestedWide,
	}, &last, seen)
	// Nested Edit keeps its gutter for input and diff.
	c.progressWith(&b, activity.Event{
		Parent: 10003, Agent: "codex",
		Item: activity.Item{Number: 10003003, Kind: activity.Edit, State: activity.Completed},
		Tool: "Edit", Input: "a.go\nb.go", Output: "-old\n+new",
	}, &last, seen)
	c.progressWith(&b, activity.Event{
		Item:  activity.Item{Number: 10003, Kind: activity.Delegate, State: activity.Completed},
		Input: "codex · check",
	}, &last, seen)

	raw := b.String()
	if strings.Contains(raw, "\x1b[31mred") {
		t.Fatalf("raw escape leaked in activity command: %q", raw)
	}
	plain := withoutSGR(raw)

	wantParentMulti := "for i in 1 2; do\n  echo \"$i │ keep\" \ufffd[31mred\ufffd[0m\n\n│ bar-start\ndone"
	wantNestedMulti := "set -eu\n  printf '%s\\n' 'a │ b'\n\n│ nested-bar"
	for _, want := range []string{
		"● Bash · claude/opus\n" + wantParentMulti + "\n  ⎿ done\n",
		"● Bash · claude/opus\n" + parentWide + "\n  ⎿ done\n",
		"  ├─ ● Bash\n" + wantNestedMulti + "\n  │  ⎿ done\n",
		"  ├─ ● Bash\n" + nestedWide + "\n  │  ⎿ done\n",
		"  ├─ ● Edit\n  │  │ a.go\n  │  │ b.go\n  │  │ -old\n  │  │ +new\n  │  ⎿ done\n",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("missing expected activity block:\n%q\nin:\n%s", want, plain)
		}
	}

	// Verify wrapSelection / selectedText copies every command block cleanly without "│ ".
	rows := wrapLinesForSelection(raw, width)
	type blockCheck struct {
		name, after, before, want string
	}
	checks := []blockCheck{
		{"parent multi", "● Bash · claude/opus", "⎿ done", wantParentMulti},
		{"nested multi", "├─ ● Bash", "│  ⎿ done", wantNestedMulti},
	}
	cursor := 0
	for _, tc := range checks {
		s, e := rowRangeByMarkers(t, rows[cursor:], tc.after, tc.before)
		s += cursor
		e += cursor
		if gotSel := selectedText(rows, width, screenPoint{0, s}, screenPoint{width - 1, e}); gotSel != tc.want {
			t.Fatalf("%s selectedText mismatch:\ngot:\n%q\nwant:\n%q", tc.name, gotSel, tc.want)
		}
		cursor = e + 2
	}

	// Specifically check soft-wrapped single-line commands (parent and nested) via wrapSelection/selectedText.
	for _, tc := range []struct {
		name, cmd string
		parent    int
	}{
		{"parent wide", parentWide, 0},
		{"nested wide", nestedWide, 10003},
	} {
		var single strings.Builder
		c.progress(&single, activity.Event{
			Parent: tc.parent, Agent: "codex",
			Item: activity.Item{Number: 9, Kind: activity.Command, State: activity.Completed},
			Tool: "Bash", Input: tc.cmd,
		})
		sRows := wrapLinesForSelection(single.String(), width)
		s, e := rowRangeByMarkers(t, sRows, "Bash", "⎿ done")
		if e <= s {
			t.Fatalf("%s expected soft-wrap at width %d, got rows %+v", tc.name, width, sRows)
		}
		if gotSel := selectedText(sRows, width, screenPoint{0, s}, screenPoint{width - 1, e}); gotSel != tc.cmd {
			t.Fatalf("%s selectedText mismatch:\ngot:  %q\nwant: %q", tc.name, gotSel, tc.cmd)
		}
	}

	// Verbose Command keeps normal stdout/stderr output on the │ gutter while command input stays clean.
	var verboseOut strings.Builder
	vc := Client{ANSI: true, Verbose: true, Width: func() int { return width }}
	vLast := 0
	vc.progressAt(&verboseOut, activity.Event{
		Item:  activity.Item{Number: 1, Kind: activity.Command, State: activity.Running},
		Tool:  "Bash",
		Input: "echo a\n  echo '│ b'\n",
	}, &vLast)
	vc.progressAt(&verboseOut, activity.Event{
		Item:   activity.Item{Number: 1, Kind: activity.Command, State: activity.Running},
		Output: "a\n│ b\n",
		Delta:  true,
	}, &vLast)
	vc.progressAt(&verboseOut, activity.Event{
		Item:      activity.Item{Number: 1, Kind: activity.Command, State: activity.Completed},
		Truncated: true,
	}, &vLast)
	vPlain := withoutSGR(verboseOut.String())
	wantVerbose := "● Bash\necho a\n  echo '│ b'\n  │ a\n  │ │ b\n  │ output truncated\n  ⎿ done\n"
	if vPlain != wantVerbose {
		t.Fatalf("verbose command got:\n%q\nwant:\n%q", vPlain, wantVerbose)
	}
	vRows := wrapLinesForSelection(verboseOut.String(), width)
	if got := selectedText(vRows, width, screenPoint{0, 1}, screenPoint{width - 1, 2}); got != "echo a\n  echo '│ b'" {
		t.Fatalf("verbose command input selection = %q", got)
	}
}

func TestHistoryCopyableCommandsAndCodeBlocks(t *testing.T) {
	const width = 34
	multiCmd := "cat <<'EOF'\n  indented │ value\n\n│ kept\nEOF\n"
	wideCmd := "go test -race -count=1 ./internal/terminal -run TestHistoryCopyable"
	replyMD := strings.Join([]string{
		"Summary:",
		"",
		"```go",
		"func f() string {",
		"  // keep indent",
		"",
		"  return \"│ ok\"",
		"}",
		"```",
		"",
		"| K | V |",
		"| --- | --- |",
		"| a | b |",
	}, "\n")

	turn := domain.Turn{
		Key:    "k1",
		Status: domain.Completed,
		Prompt: "show history",
		Reply: agent.Result{
			Text: replyMD,
			Activity: activity.Log{
				Items: []activity.Item{
					{Number: 1, Kind: activity.Command, State: activity.Completed},
					{Number: 2, Kind: activity.Command, State: activity.Completed},
				},
				Headings: map[int]activity.Heading{
					1: {Tool: "Bash"},
					2: {Tool: "Bash", Subject: "go test"},
				},
				Scripts: map[int]string{
					1: multiCmd,
					2: wideCmd,
				},
				Thoughts: []activity.Thought{
					{After: 0, Text: "checking command"},
				},
			},
		},
	}
	turn.At.Thread = "t1"
	turn.At.Epoch = 1
	turn.At.Target.Provider = "claude"

	var out strings.Builder
	c := Client{Out: &out, ANSI: true, Interactive: true, Width: func() int { return width }}
	c.renderTimeline(host.Show, &usecase.Timeline{
		Thread: domain.Thread{ID: "t1", Title: "T", Epoch: 1},
		Turns:  []domain.Turn{turn},
	}, nil)

	raw := out.String()
	plain := withoutSGR(raw)

	// Thinking and Markdown tables keep their own │ decorations.
	if !strings.Contains(plain, "💭 Thinking\n  │ checking command\n") {
		t.Fatalf("history thinking lost gutter:\n%s", plain)
	}
	if !strings.Contains(plain, "│ a │ b │") {
		t.Fatalf("history table lost column border:\n%s", plain)
	}

	// wrapSelection / selectedText extracts multi-line command, wrapped single-line command,
	// and Markdown code block without any synthetic "│ " prefix.
	rows := wrapLinesForSelection(raw, width)

	s1, e1 := rowRangeByMarkers(t, rows, "● Bash", "⎿ done")
	wantMultiCmd := strings.TrimSuffix(multiCmd, "\n")
	if got := selectedText(rows, width, screenPoint{0, s1}, screenPoint{width - 1, e1}); got != wantMultiCmd {
		t.Fatalf("history multi-line command selection mismatch:\ngot:\n%q\nwant:\n%q", got, wantMultiCmd)
	}

	s2, e2 := rowRangeByMarkers(t, rows[e1+2:], "● Bash", "⎿ done")
	s2 += e1 + 2
	e2 += e1 + 2
	if e2 <= s2 {
		t.Fatalf("expected wide history command to soft-wrap at width %d", width)
	}
	if got := selectedText(rows, width, screenPoint{0, s2}, screenPoint{width - 1, e2}); got != wideCmd {
		t.Fatalf("history wide command selection mismatch:\ngot:  %q\nwant: %q", got, wideCmd)
	}

	// A blank line and the label come first, and a blank line comes last.
	s3, e3 := rowRangeByMarkers(t, rows, "Summary:", "┌")
	s3, e3 = s3+2, e3-1
	wantCode := "func f() string {\n  // keep indent\n\n  return \"│ ok\"\n}"
	if got := selectedText(rows, width, screenPoint{0, s3}, screenPoint{width - 1, e3}); got != wantCode {
		t.Fatalf("history markdown code selection mismatch:\ngot:\n%q\nwant:\n%q", got, wantCode)
	}

	// Color is optional in an interactive terminal.
	var noColor strings.Builder
	(Client{Interactive: true, NoColor: true, Activity: "all"}).pastActivity(&noColor, turn.Reply.Activity, true)
	if !strings.Contains(noColor.String(), "\n"+multiCmd) {
		t.Fatalf("decorated interactive command without color: %q", noColor.String())
	}

	// Plain / non-interactive history and machine JSON output remain unchanged.
	var plainOut strings.Builder
	tl := &usecase.Timeline{
		Thread: domain.Thread{ID: "t1", Title: "T", Epoch: 1},
		Turns:  []domain.Turn{turn},
	}
	(Client{Out: &plainOut, NoColor: true, Activity: "all"}).renderTimeline(host.Show, tl, nil)
	if !strings.Contains(plainOut.String(), "  #1 │ cat <<'EOF'\n  #1 │   indented │ value\n  #1 │ \n  #1 │ │ kept\n  #1 │ EOF\n") {
		t.Fatalf("plain history format regressed:\n%s", plainOut.String())
	}
	if !strings.Contains(plainOut.String(), "```go\n"+wantCode+"\n```") {
		t.Fatalf("plain history markdown regressed:\n%s", plainOut.String())
	}
	rawJSON, err := json.Marshal(payload(host.Show, host.Response{Timeline: tl}))
	if err != nil {
		t.Fatalf("machine JSON marshal failed: %v", err)
	}
	var decoded usecase.Timeline
	if err := json.Unmarshal(rawJSON, &decoded); err != nil || len(decoded.Turns) != 1 || decoded.Turns[0].Reply.Activity.Scripts[1] != multiCmd || decoded.Turns[0].Reply.Text != replyMD {
		t.Fatalf("machine JSON payload regressed: err=%v decoded=%+v", err, decoded)
	}
}
