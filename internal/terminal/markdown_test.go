package terminal

import (
	"bytes"
	"strings"
	"testing"
)

func TestMarkdownRendererFullElements(t *testing.T) {
	c := Client{ANSI: true, Width: func() int { return 80 }}
	doc := strings.Join([]string{
		"# Main Title",
		"## Sub Title",
		"### Minor **bold**",
		"---",
		"> quoted *italic* ~~old~~ `code` [docs](https://example.com)",
		"- [x] done task",
		"- [ ] open task",
		"- bullet item",
		"1. numbered item",
		"",
		"| Name | Status |",
		"| --- | --- |",
		"| `codex` | OK |",
		"| claude | **Ready** |",
		"",
		"```go",
		"// comment line",
		`func main() { x := "hi \"there\""; n := 42 // inline`,
		"```",
		"```diff",
		"+added line",
		"-removed line",
		"```",
		"```",
		"plain fence",
		"```",
	}, "\n")

	got := c.renderMarkdown(doc)
	for _, want := range []string{
		"\033[1;4;36mMain Title\033[0m",
		"\033[1;36mSub Title\033[0m",
		"\033[1m",
		"────",
		"┃ ",
		"\033[3mitalic\033[0m",
		"\033[9mold\033[0m",
		"\033[36m`code`\033[0m",
		"\033[4;36mdocs\033[0m",
		"(https://example.com)",
		"☑",
		"☐",
		"•",
		"1.",
		"┌", "┬", "┐", "├", "┼", "┤", "└", "┴", "┘",
		"╭─", " go ", "╰",
		"\033[35mfunc\033[0m",
		"\033[32m\"hi \\\"there\\\"\"\033[0m",
		"\033[33m42\033[0m",
		"\033[32m+added line\033[0m",
		"\033[31m-removed line\033[0m",
		"plain fence",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("markdown missing %q in:\n%s", want, got)
		}
	}

	// Disabled ANSI / NO_COLOR passes plain sanitized text unchanged.
	plain := (Client{}).renderMarkdown("# Title\x1b[31m")
	if plain != "# Title\ufffd[31m" {
		t.Fatalf("plain = %q", plain)
	}
}

func TestMarkdownStreamChunkedAndEdgeCases(t *testing.T) {
	// Stream chunk-by-chunk across line boundaries, unclosed fence, and non-table pipes.
	var out bytes.Buffer
	ms := newMarkdownStream(&out, style{on: true}, 20) // falls back to 80
	ms.Write("")
	for _, chunk := range []string{
		"| not | a table |\n",
		"| just | pipes |\n",
		"| A | B |\n| --- | bad |\n",
		"```py\n# py comment\n",
		"def f():\r\n",
		"  return 1",
	} {
		ms.Write(chunk)
	}
	ms.Flush()

	got := out.String()
	if !strings.Contains(got, "| not | a table |") || !strings.Contains(got, "\033[35mdef\033[0m") || !strings.Contains(got, "╰") {
		t.Fatalf("stream output unexpected:\n%s", got)
	}

	// Non-ANSI stream flushes missing trailing newline cleanly.
	var plain bytes.Buffer
	pms := newMarkdownStream(&plain, style{on: false}, 80)
	pms.Write("hello")
	pms.Flush()
	if plain.String() != "hello\n" {
		t.Fatalf("plain stream = %q", plain.String())
	}

	// Helpers edge checks.
	if isHorizontalRule("--") || isHorizontalRule("-a-") || isHorizontalRule("abc") || !isHorizontalRule("* * *") {
		t.Fatal("isHorizontalRule mismatch")
	}
	if isTableSeparator("| |") {
		t.Fatal("empty separator should be false")
	}
}
