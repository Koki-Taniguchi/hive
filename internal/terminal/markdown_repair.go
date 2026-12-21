package terminal

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// repairMarkdownLine normalizes common LLM-produced Markdown quirks on a single
// non-fenced line (like json-repair for Markdown) while preserving inline code
// spans (`...`) verbatim.
func repairMarkdownLine(line string) string {
	if line == "" {
		return line
	}
	line = repairBlockPrefix(line)
	if strings.Contains(line, "［") || strings.Contains(line, "<http") || needsLinkRepair(line) {
		line = repairOutsideCodeSpans(line, repairInlineSegment)
	}
	if strings.Contains(line, "**") {
		return repairBold(line)
	}
	return line
}

func needsLinkRepair(s string) bool {
	for {
		_, rest, ok := strings.Cut(s, "]")
		if !ok {
			return false
		}
		if strings.HasPrefix(rest, " ") || strings.HasPrefix(rest, "\t") || strings.HasPrefix(rest, "（") ||
			strings.HasPrefix(rest, "( ") || strings.HasPrefix(rest, "(\t") {
			return true
		}
		s = rest
	}
}

// repairBlockPrefix fixes missing spaces after multi-# headings, full-width
// Japanese list bullets ("・"), and full-width/paren ordered list markers.
func repairBlockPrefix(line string) string {
	indent, rest := splitIndent(line)
	if rest == "" {
		return line
	}
	prefix := line[:len(line)-len(rest)]

	// Missing space after ##..###### heading (e.g. "##まとめ" -> "## まとめ").
	// Deliberately skip single "#" to avoid mangling "#123", "#ff00aa", or "#include".
	if indent == 0 && strings.HasPrefix(rest, "##") {
		level := 0
		for level < len(rest) && level < 6 && rest[level] == '#' {
			level++
		}
		if level >= 2 && level < len(rest) && rest[level] != ' ' && rest[level] != '#' {
			return rest[:level] + " " + rest[level:]
		}
	}

	// Full-width Japanese bullet "・項目" -> "- 項目".
	if after, ok := strings.CutPrefix(rest, "・"); ok {
		body := strings.TrimSpace(after)
		if body != "" {
			return prefix + "- " + body
		}
	}

	// Ordered list with full-width period "1．項目" or closing paren "1) 項目".
	i := 0
	for i < len(rest) && rest[i] >= '0' && rest[i] <= '9' {
		i++
	}
	if i > 0 && i < len(rest) {
		after := rest[i:]
		if body, ok := strings.CutPrefix(after, "．"); ok {
			body = strings.TrimSpace(body)
			if body != "" {
				return prefix + rest[:i] + ". " + body
			}
		}
		if strings.HasPrefix(after, ") ") {
			body := strings.TrimSpace(after[2:])
			if body != "" {
				return prefix + rest[:i] + ". " + body
			}
		}
	}
	return line
}

// repairOutsideCodeSpans applies fn only to segments outside `...` code spans
// so inline code literals are never altered.
func repairOutsideCodeSpans(line string, fn func(string) string) string {
	if !strings.ContainsRune(line, '`') {
		return fn(line)
	}
	var b strings.Builder
	for i := 0; i < len(line); {
		open := strings.IndexByte(line[i:], '`')
		if open < 0 {
			b.WriteString(fn(line[i:]))
			break
		}
		if open > 0 {
			b.WriteString(fn(line[i : i+open]))
		}
		start := i + open
		closeIdx := strings.IndexByte(line[start+1:], '`')
		if closeIdx < 0 {
			// Unclosed backtick: keep remainder verbatim.
			b.WriteString(line[start:])
			break
		}
		end := start + 1 + closeIdx + 1
		b.WriteString(line[start:end])
		i = end
	}
	return b.String()
}

func repairInlineSegment(s string) string {
	return repairAngleURLs(repairLinksInSegment(s))
}

// repairLinksInSegment normalizes full-width brackets/parens around links,
// stray spaces between "]" and "(", and spaces around URLs inside "(...)".
func repairLinksInSegment(s string) string {
	if !strings.Contains(s, "[") && !strings.Contains(s, "［") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		var closeTok string
		var tokLen int
		switch {
		case s[i] == '[':
			closeTok, tokLen = "]", 1
		case strings.HasPrefix(s[i:], "［"):
			closeTok, tokLen = "］", len("［")
		default:
			r, size := utf8.DecodeRuneInString(s[i:])
			b.WriteRune(r)
			i += size
			continue
		}
		closeIdx := strings.Index(s[i+tokLen:], closeTok)
		if closeIdx < 0 {
			b.WriteString(s[i:])
			break
		}
		label := s[i+tokLen : i+tokLen+closeIdx]
		afterClose := i + tokLen + closeIdx + len(closeTok)

		// Skip optional spaces between "]" and "(" / "（".
		j := afterClose
		for j < len(s) && (s[j] == ' ' || s[j] == '\t') {
			j++
		}
		var openParenLen int
		var closeParenTok string
		switch {
		case j < len(s) && s[j] == '(':
			openParenLen, closeParenTok = 1, ")"
		case strings.HasPrefix(s[j:], "（"):
			openParenLen, closeParenTok = len("（"), "）"
		}
		if openParenLen == 0 {
			b.WriteString(s[i:afterClose])
			i = afterClose
			continue
		}
		urlStart := j + openParenLen
		urlEnd := findClosingLinkParen(s, urlStart, closeParenTok)
		if urlEnd < 0 {
			b.WriteString(s[i:afterClose])
			i = afterClose
			continue
		}
		rawURL := strings.TrimSpace(s[urlStart:urlEnd])
		if _, ok := webURL(rawURL); ok {
			b.WriteByte('[')
			b.WriteString(label)
			b.WriteString("](")
			b.WriteString(rawURL)
			b.WriteByte(')')
			i = urlEnd + len(closeParenTok)
			continue
		}
		b.WriteString(s[i:afterClose])
		i = afterClose
	}
	return b.String()
}

func findClosingLinkParen(s string, start int, closeTok string) int {
	if closeTok != ")" {
		idx := strings.Index(s[start:], closeTok)
		if idx < 0 {
			return -1
		}
		return start + idx
	}
	depth := 0
	for i := start; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			if depth == 0 {
				return i
			}
			depth--
		}
	}
	return -1
}

// repairAngleURLs unwraps "<https://example.com>" autolinks into bare URLs so
// formatInline turns them into clickable OSC 8 hyperlinks.
func repairAngleURLs(s string) string {
	if !strings.Contains(s, "<http") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] == '<' {
			if closeIdx := strings.IndexByte(s[i+1:], '>'); closeIdx > 0 {
				candidate := strings.TrimSpace(s[i+1 : i+1+closeIdx])
				if _, ok := webURL(candidate); ok {
					b.WriteString(candidate)
					i += closeIdx + 2
					continue
				}
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

// repairBold tightens padding and completes an unmatched opening marker.
// Preserve code spans, rules, glob patterns and exponentiation operators.
func repairBold(line string) string {
	var b strings.Builder
	start, open := 0, -1
	inCode := false
	for i := 0; i < len(line); i++ {
		if line[i] == '`' {
			inCode = !inCode
		}
		if inCode || line[i] != '*' || i+1 == len(line) || line[i+1] != '*' {
			continue
		}
		if open < 0 {
			open = i
		} else {
			inner := line[open+2 : i]
			if trimmed := strings.TrimSpace(inner); trimmed != "" && trimmed != inner {
				b.WriteString(line[start : open+2])
				b.WriteString(trimmed)
				start = i
			}
			open = -1
		}
		i++
	}
	if start > 0 {
		b.WriteString(line[start:])
		if open >= 0 {
			open += b.Len() - len(line)
		}
		line = b.String()
	}
	if open < 0 || inCode || isHorizontalRule(strings.TrimSpace(line)) {
		return line
	}
	after := line[open+2:]
	if strings.TrimSpace(after) == "" {
		return strings.TrimRight(line[:open], " ")
	}
	r, _ := utf8.DecodeRuneInString(after)
	if r == '/' || r == '*' || unicode.IsSpace(r) {
		return line
	}
	return line + "**"
}

// parseInlineFence detects a malformed single-line fenced block such as
// "```sh brew install foo```" or "```go fmt.Println(1)" where the LLM omitted
// a newline after the language tag.
func parseInlineFence(trimmed string) (lang, body string, closed bool, ok bool) {
	if !strings.HasPrefix(trimmed, "```") {
		return "", "", false, false
	}
	rest := strings.TrimPrefix(trimmed, "```")
	if strings.HasSuffix(rest, "```") && len(rest) > 3 {
		inner := strings.TrimSpace(strings.TrimSuffix(rest, "```"))
		if inner == "" {
			return "", "", false, false
		}
		if sp := strings.IndexByte(inner, ' '); sp > 0 && isFenceLangToken(inner[:sp]) {
			return inner[:sp], strings.TrimSpace(inner[sp+1:]), true, true
		}
		return "", inner, true, true
	}
	if sp := strings.IndexByte(rest, ' '); sp > 0 && isFenceLangToken(rest[:sp]) {
		body = strings.TrimSpace(rest[sp+1:])
		if body != "" {
			return rest[:sp], body, false, true
		}
	}
	return "", "", false, false
}

var knownFenceLangs = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "shell": true, "go": true, "golang": true,
	"rust": true, "rs": true, "ts": true, "tsx": true, "js": true, "jsx": true,
	"py": true, "python": true, "json": true, "yaml": true, "yml": true, "toml": true,
	"sql": true, "diff": true, "patch": true, "md": true, "markdown": true,
	"html": true, "css": true, "c": true, "cpp": true, "java": true, "rb": true,
	"ruby": true, "txt": true, "text": true, "xml": true, "dockerfile": true, "makefile": true,
}

func isFenceLangToken(s string) bool {
	return knownFenceLangs[strings.ToLower(s)]
}
