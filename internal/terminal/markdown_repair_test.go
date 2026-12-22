package terminal

import (
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/activity"
)

func TestMarkdownRepairHandlesCommonLLMQuirks(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   string
		want string
	}{
		{"empty", "", ""},
		{"heading missing space", "##まとめ", "## まとめ"},
		{"heading h3 missing space", "###結果と考察", "### 結果と考察"},
		{"single hash issue ref preserved", "#123 は修正済み", "#123 は修正済み"},
		{"fullwidth bullet", "・項目A", "- 項目A"},
		{"indented fullwidth bullet", "  ・小項目B", "  - 小項目B"},
		{"fullwidth ordered list", "1．最初のステップ", "1. 最初のステップ"},
		{"paren ordered list", "2) 次のステップ", "2. 次のステップ"},
		{"link stray space", "[Docs] (https://example.com/a)", "[Docs](https://example.com/a)"},
		{"link fullwidth brackets and parens", "［公式］（https://example.com/jp）", "[公式](https://example.com/jp)"},
		{"link spaces inside parens", "[Go]( https://go.dev/doc )", "[Go](https://go.dev/doc)"},
		{"link non-url parens untouched", "[note] (not a url)", "[note] (not a url)"},
		{"link unclosed bracket untouched", "[unclosed", "[unclosed"},
		{"link unclosed paren untouched", "[label](https://example.com", "[label](https://example.com"},
		{"angle autolink", "See <https://example.com/x>.", "See https://example.com/x."},
		{"padded bold", "これは ** 重要 ** です", "これは **重要** です"},
		{"multiple spans", "** 重要 ** and **other**", "**重要** and **other**"},
		{"rule", "***", "***"},
		{"glob", "src/**/*.go", "src/**/*.go"},
		{"math", "2 ** 3", "2 ** 3"},
		{"spans across code", "**see `**` here**", "**see `**` here**"},
		{"unclosed trailing bold removed", "Summary text **", "Summary text"},
		{"unclosed opening bold closed", "**重要な見出し", "**重要な見出し**"},
		{"code span preserved verbatim", "Use `##not-heading` and `[a] (https://x.test)`", "Use `##not-heading` and `[a] (https://x.test)`"},
		{"unclosed code span kept verbatim", "prefix `unclosed **bold", "prefix `unclosed **bold"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := repairMarkdownLine(tc.in); got != tc.want {
				t.Fatalf("repairMarkdownLine(%q)\n got: %q\nwant: %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestRepairPreservesLiteralsAndUnstyledOutput(t *testing.T) {
	for _, tc := range []struct{ raw, visible string }{
		{"src/**/*.go", "src/**/*.go"},
		{"2 ** 3", "2 ** 3"},
		{"**see `**` here**", "see `**` here"},
		{"** padded ** plus **open", "padded plus open"},
		{"`[Docs] (https://example.com)`", "`[Docs] (https://example.com)`"},
	} {
		if got := withoutSGR((Client{ANSI: true}).renderMarkdown(tc.raw)); got != tc.visible {
			t.Errorf("%q rendered as %q, want %q", tc.raw, got, tc.visible)
		}
		if got := (Client{ANSI: true, NoColor: true}).renderMarkdown(tc.raw); got != tc.raw {
			t.Errorf("NO_COLOR changed %q to %q", tc.raw, got)
		}
	}
}

func TestMarkdownNestedLinksAndInlineFenceRendering(t *testing.T) {
	c := Client{ANSI: true, Width: func() int { return 80 }}

	// Exact case from user screenshot: **[v0.1.1 を公開しました](https://...)**
	doc := strings.Join([]string{
		"**[v0.1.1 を公開しました](https://github.com/Koki-Taniguchi/gomutator/releases/tag/v0.1.1)**。",
		"[**Bold Label**](https://example.com/a_(b))",
		"**`hive`** and *italic [link](https://example.com)* and ~~[old](https://example.com)~~",
		"# [Top Link](https://example.com)",
		"## [Sub Link](https://example.com)",
		"##まとめ",
		"・［テスト］（https://example.com/t）",
		"```sh brew install Koki-Taniguchi/tap/gomutator```",
		"```go fmt.Println(1)",
		"```",
	}, "\n")

	got := c.renderMarkdown(doc)
	for _, want := range []string{
		"\x1b]8;;https://github.com/Koki-Taniguchi/gomutator/releases/tag/v0.1.1\x1b\\\033[1;4;36mv0.1.1 を公開しました\033[0m\x1b]8;;\x1b\\",
		"(github.com)",
		"\x1b]8;;https://example.com/a_(b)\x1b\\\033[1;4;36mBold Label\033[0m\x1b]8;;\x1b\\",
		"\033[1;36m`hive`\033[0m",
		"\x1b]8;;https://example.com\x1b\\\033[3;4;36mlink\033[0m\x1b]8;;\x1b\\",
		"\x1b]8;;https://example.com\x1b\\\033[9;4;36mold\033[0m\x1b]8;;\x1b\\",
		"\x1b]8;;https://example.com\x1b\\\033[1;4;36mTop Link\033[0m\x1b]8;;\x1b\\",
		"\033[1;36mまとめ\033[0m",
		"\x1b]8;;https://example.com/t\x1b\\\033[4;36mテスト\033[0m\x1b]8;;\x1b\\",
		"brew install Koki-Taniguchi/tap/gomutator",
		"fmt.Println(",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%q", want, got)
		}
	}
	if !strings.Contains(withoutSGR(got), "fmt.Println(1)") {
		t.Fatalf("missing highlighted inline go code:\n%s", withoutSGR(got))
	}
	if strings.Contains(withoutSGR(got), "[v0.1.1 を公開しました](https://") {
		t.Fatalf("bold link was not rendered as hyperlink:\n%s", withoutSGR(got))
	}

	// parseLink handles nested brackets in label cleanly.
	if label, raw, _, ok := parseLink("[a [b] c](https://example.com)", 0); !ok || label != "a [b] c" || raw != "https://example.com" {
		t.Fatalf("nested bracket link failed: (%q, %q, %v)", label, raw, ok)
	}
	// parseInlineFence handles plain single-line fence without lang and rejects invalid tokens.
	if lang, body, closed, ok := parseInlineFence("```hello world```"); !ok || lang != "" || body != "hello world" || !closed {
		t.Fatalf("plain inline fence failed: (%q, %q, %v, %v)", lang, body, closed, ok)
	}
	if _, _, _, ok := parseInlineFence("``````"); ok {
		t.Fatal("empty fence should not match inline fence")
	}
	if isFenceLangToken("") || isFenceLangToken("invalid!lang") || isFenceLangToken(strings.Repeat("a", 25)) {
		t.Fatal("invalid fence lang token accepted")
	}
}

func TestActivityDeduplicatesRedundantToolInput(t *testing.T) {
	c := Client{ANSI: true, Interactive: true, Activity: "all"}
	var b strings.Builder
	last := 0
	c.progressAt(&b, activity.Event{
		Item:  activity.Item{Number: 1, Kind: activity.MCP, State: activity.Running},
		Tool:  "memory_write",
		Input: "memory_write",
		Agent: "codex/gpt-6.3-astra",
	}, &last)
	got := withoutSGR(b.String())
	if strings.Contains(got, "memory_write(memory_write)") {
		t.Fatalf("redundant tool(tool) should be suppressed: %q", got)
	}
	if !strings.Contains(got, "● memory_write · codex/gpt-6.3-astra") {
		t.Fatalf("unexpected tool line: %q", got)
	}
}
