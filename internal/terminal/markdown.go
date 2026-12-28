package terminal

import (
	"fmt"
	"io"
	"net/url"
	"strings"
	"unicode"

	"github.com/Koki-Taniguchi/hive/internal/lineinput"
)

// markdownStream formats Markdown progressively line by line as chunks arrive
// from an agent. When styling is disabled, sanitized plain text is passed
// through immediately without buffering so non-ANSI tests and pipes stay exact.
type markdownStream struct {
	w          io.Writer
	st         style
	width      func() int
	buf        strings.Builder
	inFence    bool
	fenceLang  string
	tableLines []string
	endedNL    bool
	blank      bool // nothing is above, or the line above is empty
	afterFence bool
}

func newMarkdownStream(w io.Writer, st style, width func() int) *markdownStream {
	return &markdownStream{w: w, st: st, width: width, endedNL: true, blank: true}
}

func (m *markdownStream) Write(chunk string) {
	if chunk == "" {
		return
	}
	if !m.st.on {
		safe := Safe(chunk)
		fmt.Fprint(m.w, safe)
		m.endedNL = strings.HasSuffix(safe, "\n")
		return
	}
	consumeLines(&m.buf, chunk, m.emitLine)
}

func (m *markdownStream) Flush() {
	if !m.st.on {
		if !m.endedNL {
			fmt.Fprintln(m.w)
			m.endedNL = true
		}
		return
	}
	if m.buf.Len() > 0 {
		m.emitLine(strings.TrimSuffix(m.buf.String(), "\r"))
		m.buf.Reset()
	}
	m.flushTable()
	m.inFence = false
	m.fenceLang = ""
}

func (m *markdownStream) emitLine(raw string) {
	line := Safe(raw)
	trimmed := strings.TrimSpace(line)

	// Code fence open/close (also repairs inline single-line fences like "```sh cmd```").
	if strings.HasPrefix(trimmed, "```") {
		m.flushTable()
		if !m.inFence {
			if lang, body, closed, ok := parseInlineFence(trimmed); ok {
				m.emitFenceHeader(lang)
				m.println(m.highlightCodeLine(body, lang))
				if closed {
					m.afterFence = true
				} else {
					m.inFence = true
					m.fenceLang = lang
				}
				return
			}
			m.inFence = true
			m.fenceLang = strings.TrimSpace(strings.TrimPrefix(trimmed, "```"))
			m.emitFenceHeader(m.fenceLang)
		} else {
			m.afterFence = true
			m.inFence = false
			m.fenceLang = ""
		}
		return
	}
	if m.inFence {
		m.println(m.highlightCodeLine(line, m.fenceLang))
		return
	}
	if m.afterFence && !m.blank && trimmed != "" {
		m.println("")
	}
	m.afterFence = false

	line = repairMarkdownLine(line)
	trimmed = strings.TrimSpace(line)

	// Buffer contiguous Markdown table rows so we can align columns cleanly.
	if isTableRow(trimmed) {
		m.tableLines = append(m.tableLines, trimmed)
		return
	}
	m.flushTable()

	m.println(m.formatBlockLine(line))
}

// A code block has no frame. Blank lines and color set it apart, and its
// lines carry no decoration, so copying them yields the exact code.
func (m *markdownStream) emitFenceHeader(lang string) {
	if !m.blank {
		m.println("")
	}
	m.afterFence = false
	if lang != "" {
		m.println(m.st.dim(truncateCells(field(lang), lineinput.TerminalWidth(m.width))))
	}
}

func (m *markdownStream) println(line string) {
	fmt.Fprintln(m.w, line)
	m.blank = line == ""
}

func (m *markdownStream) formatBlockLine(line string) string {
	trimmed := strings.TrimSpace(line)
	if isHorizontalRule(trimmed) {
		return m.st.dim(strings.Repeat("─", lineinput.TerminalWidth(m.width)))
	}
	// Headings (# .. ######).
	if level, title, ok := parseHeading(line); ok {
		switch level {
		case 1:
			return "\n" + m.formatInlineStyled(title, "1;4;36")
		case 2:
			return "\n" + m.formatInlineStyled(title, "1;36")
		default:
			return m.formatInlineStyled(title, "1")
		}
	}
	// Blockquote. The marker stays as is, so a copied quote is still Markdown.
	if quote, ok := strings.CutPrefix(trimmed, ">"); ok {
		return m.st.dim("> ") + m.st.dim(m.formatInline(strings.TrimSpace(quote)))
	}
	// Task list / unordered list / ordered list with clean left margin.
	// Level 1 uses cyan bullets; level 2 and deeper share magenta sub-bullets
	// so nested items stand apart cleanly from top-level categories.
	indent, rest := splitIndent(line)
	pad := "  " + strings.Repeat(" ", indent)
	switch {
	case strings.HasPrefix(rest, "- [x] ") || strings.HasPrefix(rest, "- [X] "):
		return pad + m.st.green("☑") + " " + m.formatInline(rest[6:])
	case strings.HasPrefix(rest, "- [ ] "):
		return pad + m.st.dim("☐") + " " + m.formatInline(rest[6:])
	case strings.HasPrefix(rest, "- ") || strings.HasPrefix(rest, "* ") || strings.HasPrefix(rest, "+ "):
		bullet := m.st.cyan("•")
		if indent > 0 {
			bullet = m.st.magenta("◦")
		}
		return pad + bullet + " " + m.formatInline(rest[2:])
	}
	if num, body, ok := parseOrderedList(rest); ok {
		marker := m.st.cyan(num + ".")
		if indent > 0 {
			marker = m.st.magenta(num + ".")
		}
		return pad + marker + " " + m.formatInline(body)
	}
	return m.formatInline(line)
}

func splitIndent(line string) (cols int, rest string) {
	i := 0
	for i < len(line) {
		switch line[i] {
		case ' ':
			cols++
		case '\t':
			cols += 2
		default:
			return cols, line[i:]
		}
		i++
	}
	return cols, ""
}

func isHorizontalRule(trimmed string) bool {
	if len(trimmed) < 3 {
		return false
	}
	ch := trimmed[0]
	if ch != '-' && ch != '*' && ch != '_' {
		return false
	}
	count := 0
	for i := range len(trimmed) {
		switch trimmed[i] {
		case ch:
			count++
		case ' ':
		default:
			return false
		}
	}
	return count >= 3
}

func parseHeading(line string) (int, string, bool) {
	level := 0
	for level < len(line) && level < 6 && line[level] == '#' {
		level++
	}
	if level == 0 || level >= len(line) || line[level] != ' ' {
		return 0, "", false
	}
	return level, strings.TrimSpace(line[level+1:]), true
}

func parseOrderedList(rest string) (string, string, bool) {
	i := 0
	for i < len(rest) && rest[i] >= '0' && rest[i] <= '9' {
		i++
	}
	if i == 0 || i+1 >= len(rest) || rest[i] != '.' || rest[i+1] != ' ' {
		return "", "", false
	}
	return rest[:i], rest[i+2:], true
}

// formatInline renders `code`, **bold**, ~~strike~~, *italic*, [label](url),
// and bare http(s) URLs. Nested inline formatting such as **[label](url)** or
// **`code`** is handled recursively so links inside emphasis stay clickable.
func (m *markdownStream) formatInline(s string) string {
	return m.formatInlineStyled(s, "")
}

func combineSGR(base, extra string) string {
	if base == "" {
		return extra
	}
	if extra == "" {
		return base
	}
	seen := map[string]bool{}
	var parts []string
	for _, s := range []string{base, extra} {
		for tok := range strings.SplitSeq(s, ";") {
			if tok != "" && !seen[tok] {
				seen[tok] = true
				parts = append(parts, tok)
			}
		}
	}
	return strings.Join(parts, ";")
}

// emphasisEnd skips literal delimiters inside inline code.
func emphasisEnd(s, marker string) int {
	for i := 0; i < len(s); i++ {
		if s[i] == '`' {
			if n := strings.IndexByte(s[i+1:], '`'); n >= 0 {
				i += n + 1
				continue
			}
		}
		if s[i] == marker[0] && strings.HasPrefix(s[i:], marker) {
			return i
		}
	}
	return -1
}

func (m *markdownStream) formatInlineStyled(s, baseSGR string) string {
	plain := func(text string) string {
		if baseSGR != "" {
			return m.st.wrap(baseSGR, text)
		}
		return text
	}
	if !strings.ContainsAny(s, "`*~[") && !strings.Contains(s, "http") {
		return plain(s)
	}
	var b strings.Builder
	start := 0
	for i := 0; i < len(s); {
		switch s[i] {
		case '`':
			if end := strings.IndexByte(s[i+1:], '`'); end >= 0 {
				b.WriteString(plain(s[start:i]))
				code := s[i+1 : i+1+end]
				b.WriteString(m.st.wrap(combineSGR(baseSGR, "36"), "`"+code+"`"))
				i += end + 2
				start = i
				continue
			}
		case '*':
			if strings.HasPrefix(s[i:], "**") {
				if end := emphasisEnd(s[i+2:], "**"); end > 0 {
					b.WriteString(plain(s[start:i]))
					b.WriteString(m.formatInlineStyled(s[i+2:i+2+end], combineSGR(baseSGR, "1")))
					i += end + 4
					start = i
					continue
				}
				// Do not reinterpret the second '*' of a literal glob as italic.
				i += 2
				continue
			} else if end := emphasisEnd(s[i+1:], "*"); end > 0 && s[i+1] != ' ' {
				b.WriteString(plain(s[start:i]))
				b.WriteString(m.formatInlineStyled(s[i+1:i+1+end], combineSGR(baseSGR, "3")))
				i += end + 2
				start = i
				continue
			}
		case '~':
			if strings.HasPrefix(s[i:], "~~") {
				if end := emphasisEnd(s[i+2:], "~~"); end > 0 {
					b.WriteString(plain(s[start:i]))
					b.WriteString(m.formatInlineStyled(s[i+2:i+2+end], combineSGR(baseSGR, "9")))
					i += end + 4
					start = i
					continue
				}
			}
		case '[':
			if label, raw, end, ok := parseLink(s, i); ok {
				b.WriteString(plain(s[start:i]))
				linkSGR := combineSGR(baseSGR, "4;36")
				if strings.HasPrefix(label, "**") && strings.HasSuffix(label, "**") && len(label) > 4 {
					linkSGR = combineSGR(combineSGR(baseSGR, "1"), "4;36")
				}
				text, hint, target := linkParts(stripInlineMarkers(label), raw)
				m.writeHyperlink(&b, target, m.st.wrap(linkSGR, text))
				if hint != "" {
					b.WriteByte(' ')
					m.writeHyperlink(&b, target, m.st.dim(hint))
				}
				i = end
				start = i
				continue
			}
		case 'h':
			if n := bareURLLen(s[i:]); n > 0 {
				b.WriteString(plain(s[start:i]))
				link := s[i : i+n]
				m.writeHyperlink(&b, link, m.st.wrap(combineSGR(baseSGR, "4;36"), link))
				i += n
				start = i
				continue
			}
		}
		i++
	}
	if start == 0 {
		return plain(s)
	}
	b.WriteString(plain(s[start:]))
	return b.String()
}

// writeHyperlink wraps text in an OSC 8 hyperlink. The target must come from
// webURL, which admits printable ASCII only, so it can never end the sequence
// early or smuggle other escapes.
func (m *markdownStream) writeHyperlink(b *strings.Builder, target, text string) {
	if !m.st.on || target == "" {
		b.WriteString(text)
		return
	}
	b.Grow(len(target) + len(text) + 14)
	b.WriteString("\x1b]8;;")
	b.WriteString(target)
	b.WriteString("\x1b\\")
	b.WriteString(text)
	b.WriteString("\x1b]8;;\x1b\\")
}

// parseLink parses [label](url) starting at s[i] == '[' and returns the index
// just past the closing ')'. Supports nested brackets in label and balanced
// parentheses inside URLs (such as Wikipedia links).
func parseLink(s string, i int) (label, raw string, end int, ok bool) {
	depth := 0
	closeBracket := -1
	for j := i + 1; j < len(s); j++ {
		switch s[j] {
		case '[':
			depth++
		case ']':
			if depth == 0 {
				closeBracket = j
			} else {
				depth--
			}
		}
		if closeBracket >= 0 {
			break
		}
	}
	if closeBracket < 0 {
		return "", "", 0, false
	}
	after := closeBracket + 1
	if after >= len(s) || s[after] != '(' {
		return "", "", 0, false
	}
	closeParen := findClosingLinkParen(s, after+1, ")")
	if closeParen < 0 {
		return "", "", 0, false
	}
	return s[i+1 : closeBracket], strings.TrimSpace(s[after+1 : closeParen]), closeParen + 1, true
}

// linkParts decides how [label](raw) reads: the visible text, a dim hint after
// it, and the OSC 8 target. A safe http(s) link shows only its host as the
// hint, so the real destination stays visible without a long query string;
// any other link keeps the raw URL as a non-clickable hint.
func linkParts(label, raw string) (text, hint, target string) {
	u, ok := webURL(raw)
	if !ok {
		if raw != "" {
			hint = "(" + raw + ")"
		}
		return label, hint, ""
	}
	if label == "" {
		label = raw
	}
	if label != raw && label != u.Host {
		hint = "(" + u.Host + ")"
	}
	return label, hint, raw
}

// webURL accepts an absolute http(s) URL made only of printable ASCII, so it
// carries no whitespace, ESC, BEL, or other control byte into OSC 8.
func webURL(raw string) (*url.URL, bool) {
	for i := range len(raw) {
		if raw[i] <= ' ' || raw[i] > '~' {
			return nil, false
		}
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, false
	}
	return u, true
}

// bareURLLen returns the length of the http(s) URL at the start of s, leaving
// out trailing sentence punctuation and an unmatched closing bracket, or 0 when
// s does not start with a safe URL. Non-ASCII such as 。 or 、 ends the URL.
func bareURLLen(s string) int {
	if !strings.HasPrefix(s, "http://") && !strings.HasPrefix(s, "https://") {
		return 0
	}
	n := 0
	for n < len(s) && s[n] > ' ' && s[n] <= '~' && !strings.ContainsRune("<>\"`", rune(s[n])) {
		n++
	}
trim:
	for n > 0 {
		switch s[n-1] {
		case '.', ',', ';', ':', '!', '?', '\'', '*', '_', '~':
		case ')':
			if strings.Count(s[:n], "(") >= strings.Count(s[:n], ")") {
				break trim
			}
		case ']':
			if strings.Count(s[:n], "[") >= strings.Count(s[:n], "]") {
				break trim
			}
		default:
			break trim
		}
		n--
	}
	if _, ok := webURL(s[:n]); !ok {
		return 0
	}
	return n
}

// stripInlineMarkers drops bold, strike, and code markers and reduces
// [label](url) to the text formatInline shows for it, so table columns size to
// the rendered link rather than its raw Markdown.
func stripInlineMarkers(s string) string {
	if !strings.ContainsAny(s, "`*~[") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		if strings.HasPrefix(s[i:], "**") || strings.HasPrefix(s[i:], "~~") {
			i += 2
			continue
		}
		if s[i] == '[' {
			if label, raw, end, ok := parseLink(s, i); ok {
				text, hint, _ := linkParts(label, raw)
				b.WriteString(text)
				if hint != "" {
					b.WriteString(" " + hint)
				}
				i = end
				continue
			}
		}
		if s[i] == '`' {
			i++
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

var codeKeywords = map[string]bool{
	"func": true, "type": true, "struct": true, "interface": true, "return": true,
	"if": true, "else": true, "for": true, "range": true, "switch": true, "case": true,
	"default": true, "defer": true, "go": true, "select": true, "package": true, "import": true,
	"var": true, "const": true, "chan": true, "map": true, "nil": true, "true": true, "false": true,
	"fn": true, "let": true, "mut": true, "pub": true, "impl": true, "match": true, "use": true,
	"def": true, "class": true, "async": true, "await": true, "from": true, "in": true,
	"function": true, "export": true, "try": true, "catch": true, "throw": true, "new": true,
}

// highlightCodeLine applies lightweight syntax highlighting for diffs,
// comments, strings, numbers, and common keywords without external grammars.
func (m *markdownStream) highlightCodeLine(line, lang string) string {
	if lang == "" {
		// Often output or a message rather than code. Match inline `code`.
		return m.st.cyan(line)
	}
	if lang == "diff" || lang == "patch" {
		return m.st.diffLine(line)
	}
	trimmed := strings.TrimSpace(line)
	if strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "#") {
		return m.st.dim(line)
	}
	var b strings.Builder
	runes := []rune(line)
	for i := 0; i < len(runes); {
		r := runes[i]
		if r == '/' && i+1 < len(runes) && runes[i+1] == '/' {
			b.WriteString(m.st.dim(string(runes[i:])))
			break
		}
		if r == '"' || r == '\'' {
			quote := r
			j := i + 1
			for j < len(runes) && runes[j] != quote {
				if runes[j] == '\\' && j+1 < len(runes) {
					j += 2
					continue
				}
				j++
			}
			if j < len(runes) {
				j++
			}
			b.WriteString(m.st.green(string(runes[i:j])))
			i = j
			continue
		}
		if unicode.IsLetter(r) || r == '_' {
			j := i + 1
			for j < len(runes) && (unicode.IsLetter(runes[j]) || unicode.IsDigit(runes[j]) || runes[j] == '_') {
				j++
			}
			word := string(runes[i:j])
			if codeKeywords[word] {
				b.WriteString(m.st.magenta(word))
			} else {
				b.WriteString(word)
			}
			i = j
			continue
		}
		if unicode.IsDigit(r) {
			j := i + 1
			for j < len(runes) && (unicode.IsDigit(runes[j]) || runes[j] == '.' || runes[j] == '_') {
				j++
			}
			b.WriteString(m.st.yellow(string(runes[i:j])))
			i = j
			continue
		}
		b.WriteRune(r)
		i++
	}
	return b.String()
}

// renderMarkdown formats a complete Markdown document into styled terminal text.
func (c Client) renderMarkdown(text string) string {
	st := c.style()
	if !st.on {
		return Safe(text)
	}
	var out strings.Builder
	out.Grow(len(text))
	stream := newMarkdownStream(&out, st, c.Width)
	stream.Write(text)
	stream.Flush()
	return strings.TrimSuffix(out.String(), "\n")
}
