package terminal

import (
	"fmt"
	"io"
	"net/url"
	"regexp"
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
	width      int
	buf        strings.Builder
	inFence    bool
	fenceLang  string
	tableLines []string
	endedNL    bool
}

func newMarkdownStream(w io.Writer, st style, width int) *markdownStream {
	if width < 40 {
		width = 80
	}
	return &markdownStream{w: w, st: st, width: width, endedNL: true}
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
	m.buf.WriteString(chunk)
	s := m.buf.String()
	for {
		idx := strings.IndexByte(s, '\n')
		if idx < 0 {
			break
		}
		line := strings.TrimSuffix(s[:idx], "\r")
		s = s[idx+1:]
		m.emitLine(line)
	}
	m.buf.Reset()
	m.buf.WriteString(s)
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
	if m.inFence {
		m.emitFenceFooter()
		m.inFence = false
		m.fenceLang = ""
	}
}

func (m *markdownStream) emitLine(raw string) {
	line := Safe(raw)
	trimmed := strings.TrimSpace(line)

	// Code fence open/close.
	if strings.HasPrefix(trimmed, "```") {
		m.flushTable()
		if !m.inFence {
			m.inFence = true
			m.fenceLang = strings.TrimSpace(strings.TrimPrefix(trimmed, "```"))
			m.emitFenceHeader(m.fenceLang)
		} else {
			m.emitFenceFooter()
			m.inFence = false
			m.fenceLang = ""
		}
		return
	}
	if m.inFence {
		fmt.Fprintf(m.w, "%s %s\n", m.st.dim("│"), m.highlightCodeLine(line, m.fenceLang))
		return
	}

	// Buffer contiguous Markdown table rows so we can align columns cleanly.
	if isTableRow(trimmed) {
		m.tableLines = append(m.tableLines, trimmed)
		return
	}
	m.flushTable()

	fmt.Fprintln(m.w, m.formatBlockLine(line))
}

func (m *markdownStream) emitFenceHeader(lang string) {
	barLen := max(12, min(m.width-4, 56))
	if lang != "" {
		label := " " + field(lang) + " "
		rem := max(4, barLen-lineinput.VisibleWidth(label)-2)
		fmt.Fprintf(m.w, "%s%s%s\n", m.st.dim("╭─"), m.st.boldCyan(label), m.st.dim(strings.Repeat("─", rem)))
		return
	}
	fmt.Fprintln(m.w, m.st.dim("╭"+strings.Repeat("─", barLen)))
}

func (m *markdownStream) emitFenceFooter() {
	barLen := max(12, min(m.width-4, 56))
	fmt.Fprintln(m.w, m.st.dim("╰"+strings.Repeat("─", barLen)))
}

func (m *markdownStream) flushTable() {
	if len(m.tableLines) == 0 {
		return
	}
	rows := m.tableLines
	m.tableLines = nil

	if len(rows) < 2 || !isTableSeparator(rows[1]) {
		for _, r := range rows {
			fmt.Fprintln(m.w, m.formatInline(r))
		}
		return
	}

	parsed := make([][]string, 0, len(rows)-1)
	colCount := 0
	for i, r := range rows {
		if i == 1 {
			continue
		}
		cells := splitTableCells(r)
		colCount = max(colCount, len(cells))
		parsed = append(parsed, cells)
	}
	rendered := make([][]string, len(parsed))
	widths := make([]int, colCount)
	for rIdx, row := range parsed {
		rendered[rIdx] = make([]string, colCount)
		for c := range colCount {
			cell := ""
			if c < len(row) {
				cell = row[c]
			}
			formatted := m.formatInline(cell)
			if rIdx == 0 {
				formatted = m.st.bold(stripInlineMarkers(cell))
			}
			rendered[rIdx][c] = formatted
			widths[c] = max(widths[c], lineinput.VisibleWidth(osc8Seq.ReplaceAllString(formatted, "")))
		}
	}

	drawBorder := func(left, mid, right string) {
		var b strings.Builder
		b.WriteString(left)
		for i, w := range widths {
			if i > 0 {
				b.WriteString(mid)
			}
			b.WriteString(strings.Repeat("─", w+2))
		}
		b.WriteString(right)
		fmt.Fprintln(m.w, m.st.dim(b.String()))
	}

	drawBorder("┌", "┬", "┐")
	for rIdx, row := range rendered {
		var b strings.Builder
		b.WriteString(m.st.dim("│"))
		for c, formatted := range row {
			pad := max(0, widths[c]-lineinput.VisibleWidth(osc8Seq.ReplaceAllString(formatted, "")))
			b.WriteByte(' ')
			b.WriteString(formatted)
			b.WriteString(strings.Repeat(" ", pad+1))
			b.WriteString(m.st.dim("│"))
		}
		fmt.Fprintln(m.w, b.String())
		if rIdx == 0 && len(rendered) > 1 {
			drawBorder("├", "┼", "┤")
		}
	}
	drawBorder("└", "┴", "┘")
}

func isTableRow(trimmed string) bool {
	return strings.HasPrefix(trimmed, "|") && strings.HasSuffix(trimmed, "|") && strings.Count(trimmed, "|") >= 2
}

func isTableSeparator(trimmed string) bool {
	cells := splitTableCells(trimmed)
	if len(cells) == 0 {
		return false
	}
	for _, cell := range cells {
		c := strings.Trim(cell, ": -")
		if c != "" || !strings.Contains(cell, "-") {
			return false
		}
	}
	return true
}

func splitTableCells(row string) []string {
	inner := strings.TrimSuffix(strings.TrimPrefix(row, "|"), "|")
	parts := strings.Split(inner, "|")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}

func (m *markdownStream) formatBlockLine(line string) string {
	trimmed := strings.TrimSpace(line)
	if isHorizontalRule(trimmed) {
		return m.st.dim(strings.Repeat("─", min(m.width, 60)))
	}
	// Headings (# .. ######).
	if level, title, ok := parseHeading(line); ok {
		styled := m.formatInline(title)
		switch level {
		case 1:
			return "\n" + m.st.wrap("1;4;36", stripInlineMarkers(title))
		case 2:
			return "\n" + m.st.boldCyan(stripInlineMarkers(title))
		default:
			return m.st.bold(styled)
		}
	}
	// Blockquote.
	if quote, ok := strings.CutPrefix(trimmed, ">"); ok {
		return m.st.dim("┃ ") + m.st.dim(m.formatInline(strings.TrimSpace(quote)))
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
// and bare http(s) URLs. Safe http(s) links become OSC 8 hyperlinks so a long
// URL stays clickable as a short label instead of wrapping across lines.
func (m *markdownStream) formatInline(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		switch s[i] {
		case '`':
			if end := strings.IndexByte(s[i+1:], '`'); end >= 0 {
				code := s[i+1 : i+1+end]
				b.WriteString(m.st.wrap("36", "`"+code+"`"))
				i += end + 2
				continue
			}
		case '*':
			if strings.HasPrefix(s[i:], "**") {
				if end := strings.Index(s[i+2:], "**"); end > 0 {
					b.WriteString(m.st.bold(s[i+2 : i+2+end]))
					i += end + 4
					continue
				}
			} else if end := strings.IndexByte(s[i+1:], '*'); end > 0 && s[i+1] != ' ' {
				b.WriteString(m.st.wrap("3", s[i+1:i+1+end]))
				i += end + 2
				continue
			}
		case '~':
			if strings.HasPrefix(s[i:], "~~") {
				if end := strings.Index(s[i+2:], "~~"); end > 0 {
					b.WriteString(m.st.wrap("9", s[i+2:i+2+end]))
					i += end + 4
					continue
				}
			}
		case '[':
			if label, raw, end, ok := parseLink(s, i); ok {
				text, hint, target := linkParts(label, raw)
				b.WriteString(m.hyperlink(target, m.st.wrap("4;36", text)))
				if hint != "" {
					b.WriteString(" " + m.hyperlink(target, m.st.dim(hint)))
				}
				i = end
				continue
			}
		case 'h':
			if n := bareURLLen(s[i:]); n > 0 {
				link := s[i : i+n]
				b.WriteString(m.hyperlink(link, m.st.wrap("4;36", link)))
				i += n
				continue
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

// osc8Seq matches the OSC 8 open/close sequences hyperlink emits, which
// lineinput.VisibleWidth would otherwise count as visible text.
var osc8Seq = regexp.MustCompile(`\x1b\]8;;[^\x1b]*\x1b\\`)

// hyperlink wraps text in an OSC 8 hyperlink to target. target must come from
// webURL, which admits printable ASCII only, so it can never end the sequence
// early or smuggle other escapes.
func (m *markdownStream) hyperlink(target, text string) string {
	if !m.st.on || target == "" {
		return text
	}
	return "\x1b]8;;" + target + "\x1b\\" + text + "\x1b]8;;\x1b\\"
}

// parseLink parses [label](url) starting at s[i] == '[' and returns the index
// just past the closing ')'.
func parseLink(s string, i int) (label, raw string, end int, ok bool) {
	closeBracket := strings.IndexByte(s[i+1:], ']')
	if closeBracket < 0 {
		return "", "", 0, false
	}
	after := i + 1 + closeBracket + 1
	if after >= len(s) || s[after] != '(' {
		return "", "", 0, false
	}
	closeParen := strings.IndexByte(s[after+1:], ')')
	if closeParen < 0 {
		return "", "", 0, false
	}
	return s[i+1 : i+1+closeBracket], s[after+1 : after+1+closeParen], after + 1 + closeParen + 1, true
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
	if lang == "diff" || lang == "patch" {
		return m.st.diffLine(line)
	}
	trimmed := strings.TrimSpace(line)
	if strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "#") && lang != "" {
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
	width := 80
	if c.Width != nil {
		if w := c.Width(); w >= 40 {
			width = w
		}
	}
	var out strings.Builder
	stream := newMarkdownStream(&out, st, width)
	stream.Write(text)
	stream.Flush()
	return strings.TrimSuffix(out.String(), "\n")
}
