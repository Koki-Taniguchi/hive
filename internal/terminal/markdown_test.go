package terminal

import (
	"bytes"
	"regexp"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/lineinput"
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
		"\x1b]8;;https://example.com\x1b\\\033[4;36mdocs\033[0m\x1b]8;;\x1b\\  \x1b]8;;https://example.com\x1b\\\033[2mhttps://example.com\033[0m\x1b]8;;\x1b\\",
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

// osc8 is the exact OSC 8 hyperlink the renderer must emit around text.
func osc8(target, text string) string {
	return "\x1b]8;;" + target + "\x1b\\" + text + "\x1b]8;;\x1b\\"
}

var sgrSeq = regexp.MustCompile(`\x1b\[[0-9;]*m`)

// visibleText is what the terminal grid shows: no OSC 8 targets, no SGR.
func visibleText(s string) string {
	return sgrSeq.ReplaceAllString(osc8Seq.ReplaceAllString(s, ""), "")
}

func TestMarkdownLinkOSC8(t *testing.T) {
	m := &markdownStream{st: style{on: true}}
	tbs := "https://newsdig.tbs.co.jp/articles/-/1234567?utm_source=feed&utm_medium=rss&display=1"
	// labeled is a clickable label followed by the full, clickable URL.
	labeled := func(label, u string) string {
		return osc8(u, "\033[4;36m"+label+"\033[0m") + "  " + osc8(u, "\033[2m"+u+"\033[0m")
	}
	for _, tc := range []struct{ in, want string }{
		// Label and the full URL are both OSC 8 links, the URL set off by spaces.
		{"[TBS](" + tbs + ")", labeled("TBS", tbs)},
		{"[example.com:8080](http://example.com:8080/x)", labeled("example.com:8080", "http://example.com:8080/x")},
		// The URL is not repeated when the label already is the URL.
		{"[https://example.com/a](https://example.com/a)", osc8("https://example.com/a", "\033[4;36mhttps://example.com/a\033[0m")},
		// An empty label falls back to the URL so something stays clickable.
		{"[](https://example.com)", osc8("https://example.com", "\033[4;36mhttps://example.com\033[0m")},
		// Scheme matching is case-insensitive; the original text is the target.
		{"[x](HTTPS://Example.com)", labeled("x", "HTTPS://Example.com")},
		// Non-http(s) and malformed links render safely without OSC 8.
		{"[x](javascript:alert%281%29)", "\033[4;36mx\033[0m \033[2m(javascript:alert%281%29)\033[0m"},
		{"[cfg](file:///etc/passwd)", "\033[4;36mcfg\033[0m \033[2m(file:///etc/passwd)\033[0m"},
		{"[doc](docs/guide.md)", "\033[4;36mdoc\033[0m \033[2m(docs/guide.md)\033[0m"},
		{"[x](https:///nohost)", "\033[4;36mx\033[0m \033[2m(https:///nohost)\033[0m"},
		{"[x](https://example.com/%zz)", "\033[4;36mx\033[0m \033[2m(https://example.com/%zz)\033[0m"},
		{"[x](https://example.com/a b)", "\033[4;36mx\033[0m \033[2m(https://example.com/a b)\033[0m"},
		{"[anchor]()", "\033[4;36manchor\033[0m"},
		{"[](#top)", " \033[2m(#top)\033[0m"},
		// Brackets that are not a link stay literal.
		{"[x] done", "[x] done"},
		{"[x]", "[x]"},
		{"[x](open", "[x](open"},
	} {
		if got := m.formatInline(tc.in); got != tc.want {
			t.Errorf("formatInline(%q)\n got %q\nwant %q", tc.in, got, tc.want)
		}
	}
}

// Terminals without OSC 8 click support find links by scanning the visible
// text for URLs, so the full URL must appear with no bracket touching it.
func TestMarkdownLinkVisibleURLForDetectors(t *testing.T) {
	oanda := "https://www.oanda.jp/lab-education/blog_30strategy/22420/?utm_source=x&id=%281%29"
	tbs := "https://newsdig.tbs.co.jp/articles/-/1234567?display=1"
	doc := "- [12月日銀会合の結果｜1.50%へ利上げ（OANDA）](" + oanda + ")\n" +
		"1. 出典: [TBS](" + tbs + ")。\n" +
		"> see [docs](https://example.com/docs), then"
	got := (Client{ANSI: true}).renderMarkdown(doc)

	vis := strings.Split(visibleText(got), "\n")
	want := []string{
		"  • 12月日銀会合の結果｜1.50%へ利上げ（OANDA）  " + oanda,
		"  1. 出典: TBS  " + tbs + "。",
		"┃ see docs  https://example.com/docs, then",
	}
	if strings.Join(vis, "\n") != strings.Join(want, "\n") {
		t.Fatalf("visible text\n got %q\nwant %q", vis, want)
	}
	// An ASCII URL scan, as terminal link detectors do, finds each full URL.
	detect := regexp.MustCompile(`https?://[\x21-\x7e]+`)
	for i, u := range []string{oanda, tbs} {
		if found := detect.FindString(vis[i]); found != u {
			t.Errorf("detected %q in %q, want %q", found, vis[i], u)
		}
	}
	if !strings.Contains(got, osc8(oanda, "\033[4;36m12月日銀会合の結果｜1.50%へ利上げ（OANDA）\033[0m")+"  "+osc8(oanda, "\033[2m"+oanda+"\033[0m")) {
		t.Fatalf("label and full URL are not both OSC 8 links:\n%q", got)
	}
}

func TestMarkdownLinkRejectsUnsafeURL(t *testing.T) {
	for _, raw := range []string{
		"javascript:alert(1)",
		"file:///etc/passwd",
		"data:text/html,hi",
		"mailto:a@example.com",
		"//example.com/path",
		"/relative/path",
		"https://",
		"https://example.com/%zz",
		"https://example.com/a b",
		"https://example.com/\ta",
		"https://example.com/\x07",
		"https://example.com/\x1b\\",
		"https://example.com/\x1b]8;;https://evil.example\x1b\\",
		"https://example.com/\x7f",
		"https://example.com/\u009c",
		"https://example.com/日本",
		"https://example.com/\ufffd",
	} {
		if webURL(raw) {
			t.Errorf("webURL(%q) accepted", raw)
		}
	}
	for _, raw := range []string{"http://example.com", "https://example.com/a?b=1#c", "https://[::1]:8080/"} {
		if !webURL(raw) {
			t.Errorf("webURL(%q) rejected", raw)
		}
	}

	// End to end, untrusted Markdown can neither smuggle escapes nor turn a
	// non-web link into OSC 8: Safe replaces control characters first, and the
	// replacement rune is itself rejected as a target.
	oscTarget := regexp.MustCompile(`\x1b\]8;;([^\x1b]*)\x1b\\`)
	c := Client{ANSI: true}
	for _, doc := range []string{
		"[x](https://example.com/\x07a) https://example.com/\x07b",
		"[x](https://example.com/\x1b]8;;https://evil.example\x1b\\a)",
		"https://example.com/\x1b]8;;javascript:alert(1)\x1b\\",
		"[x](javascript:alert%281%29) [y](file:///etc/passwd) [z](https://e.example/\u009c)",
	} {
		got := c.renderMarkdown(doc)
		for _, m := range oscTarget.FindAllStringSubmatch(got, -1) {
			if m[1] != "" && !webURL(m[1]) {
				t.Errorf("unsafe OSC 8 target %q for %q", m[1], doc)
			}
		}
		if strings.ContainsAny(visibleText(got), "\x1b\x07\u009c") {
			t.Errorf("escape leaked for %q: %q", doc, got)
		}
		if strings.Contains(got, "\x1b]8;;javascript") || strings.Contains(got, "\x1b]8;;file") || strings.Contains(got, "\x1b]8;;https://e.example") {
			t.Errorf("unsafe link became OSC 8 for %q: %q", doc, got)
		}
	}
}

func TestMarkdownBareURLOSC8(t *testing.T) {
	m := &markdownStream{st: style{on: true}}
	link := func(u string) string { return osc8(u, "\033[4;36m"+u+"\033[0m") }
	for _, tc := range []struct{ in, want string }{
		{"see https://example.com/a?b=1.", "see " + link("https://example.com/a?b=1") + "."},
		{"http://example.com, then", link("http://example.com") + ", then"},
		{"(https://example.com/x)", "(" + link("https://example.com/x") + ")"},
		{"https://en.wikipedia.org/wiki/Go_(lang)", link("https://en.wikipedia.org/wiki/Go_(lang)")},
		{"[https://example.com/x]", "[" + link("https://example.com/x") + "]"},
		{"http://[::1]", link("http://[::1]")},
		{"ok: https://example.com!?;:'*_~ next", "ok: " + link("https://example.com") + "!?;:'*_~ next"},
		{"記事はhttps://example.com/news。次は https://example.com/b、以上", "記事は" + link("https://example.com/news") + "。次は " + link("https://example.com/b") + "、以上"},
		{"<https://example.com/x>", "<" + link("https://example.com/x") + ">"},
		{`"https://example.com"`, `"` + link("https://example.com") + `"`},
		{"two https://a.example and https://b.example", "two " + link("https://a.example") + " and " + link("https://b.example")},
		// Not URLs: plain text, an empty host, other schemes, and code spans.
		{"hello https:// http", "hello https:// http"},
		{"https://.", "https://."},
		{"ftp://example.com", "ftp://example.com"},
		{"`https://example.com`", "\033[36m`https://example.com`\033[0m"},
	} {
		if got := m.formatInline(tc.in); got != tc.want {
			t.Errorf("formatInline(%q)\n got %q\nwant %q", tc.in, got, tc.want)
		}
	}
}

func TestMarkdownTableWithLinks(t *testing.T) {
	tbs := "https://newsdig.tbs.co.jp/articles/-/1234567?utm_source=feed&utm_medium=rss"
	doc := strings.Join([]string{
		"| Source | [Docs](https://example.com/docs) |",
		"| --- | --- |",
		"| TBS | [TBS](" + tbs + ") |",
		"| NHK | https://www3.nhk.or.jp/news/ |",
		"| ローカル | [設計](docs/design.md) |",
		"| short | x |",
	}, "\n")
	got := (Client{ANSI: true}).renderMarkdown(doc)

	if !strings.Contains(got, osc8(tbs, "\033[4;36mTBS\033[0m")) || !strings.Contains(got, osc8("https://www3.nhk.or.jp/news/", "\033[4;36mhttps://www3.nhk.or.jp/news/\033[0m")) {
		t.Fatalf("table cells lost hyperlinks:\n%q", got)
	}
	if !strings.Contains(got, "\033[1mDocs  https://example.com/docs\033[0m") || !strings.Contains(got, "\033[4;36m設計\033[0m \033[2m(docs/design.md)\033[0m") {
		t.Fatalf("table link text unexpected:\n%q", got)
	}
	if visible := visibleText(got); !strings.Contains(visible, " TBS  "+tbs+" ") || strings.Contains(visible, "](") {
		t.Fatalf("table cell does not show the space-delimited full URL:\n%q", got)
	}

	// Every table line has the same visible width once OSC 8 targets are skipped.
	lines := strings.Split(got, "\n")
	if len(lines) != 8 {
		t.Fatalf("table lines = %d:\n%s", len(lines), got)
	}
	want := lineinput.VisibleWidth(lines[0])
	for _, line := range lines {
		if w := lineinput.VisibleWidth(osc8Seq.ReplaceAllString(line, "")); w != want {
			t.Errorf("misaligned row (width %d, want %d): %q", w, want, line)
		}
	}

	if got, want := stripInlineMarkers("**a** [TBS]("+tbs+") `c` [f](file.md) [](https://e.example) [x"), "a TBS  "+tbs+" c f (file.md) https://e.example [x"; got != want {
		t.Fatalf("stripInlineMarkers = %q, want %q", got, want)
	}
}

func TestMarkdownLinksPlainModeHasNoEscapes(t *testing.T) {
	doc := "# [Title](https://example.com)\n- [TBS](https://newsdig.tbs.co.jp/a?b=1) and https://example.com/x.\n| a | [b](https://example.com) |\n| --- | --- |\n"
	if got := (Client{}).renderMarkdown(doc); got != doc {
		t.Fatalf("plain renderMarkdown = %q", got)
	}
	if got := (Client{ANSI: true, NoColor: true}).renderMarkdown(doc); got != doc {
		t.Fatalf("NO_COLOR renderMarkdown = %q", got)
	}

	var out bytes.Buffer
	ms := newMarkdownStream(&out, style{}, 80)
	ms.Write(doc)
	ms.Flush()
	if out.String() != doc {
		t.Fatalf("plain stream = %q", out.String())
	}

	// The inline formatter itself never emits escapes when styling is off.
	m := &markdownStream{}
	if got := m.formatInline("[TBS](https://newsdig.tbs.co.jp/a?b=1) https://example.com/x."); got != "TBS  https://newsdig.tbs.co.jp/a?b=1 https://example.com/x." {
		t.Fatalf("plain formatInline = %q", got)
	}
}
