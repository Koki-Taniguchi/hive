package memimport

import (
	"crypto/sha256"
	"fmt"
	"path"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Koki-Taniguchi/hive/internal/memory"
)

const (
	maxNoteNameBytes = 64
	maxNoteTextBytes = 1024
	minNoteRunes     = 8
)

// secretPattern preserves the pre-batch credential patterns alongside
// memory.SecretNote so imports never pass or save credentials the old filter caught.
var secretPattern = regexp.MustCompile(`(?i)(password\s*[:=]|passwd\s*[:=]|api[_ -]?key\s*[:=]|access[_ -]?key\s*[:=]|secret[_ -]?key\s*[:=]|client[_ -]?secret\s*[:=]|auth(orization)?\s*[:=]\s*\S|bearer\s+[a-z0-9._-]{12,}|-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----|sk-[a-zA-Z0-9]{16,}|gh[pousr]_[a-zA-Z0-9]{20,}|AKIA[0-9A-Z]{16}|xox[baprs]-[a-zA-Z0-9-]{10,}|AIza[0-9A-Za-z_-]{20,}|パスワード|トークン|暗証番号|秘密鍵|認証情報|機密情報|シークレット)`)

func isSecret(name, text string) bool {
	return memory.SecretNote(name, text) || secretPattern.MatchString(name) || secretPattern.MatchString(text)
}

// These replace a note that seems to contain a secret. A name is made from the
// text of a heading, so it can hold the secret too.
const (
	hiddenName = "sensitive-note"
	hiddenText = "[hidden: possible secret]"
)

// SanitizeNoteName converts an arbitrary label into a safe, concise hive note key.
func SanitizeNoteName(raw string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '.':
			b.WriteRune(r)
			prevDash = false
		case r == '-' || r == '/' || r == ' ' || r == ':':
			if b.Len() > 0 && !prevDash {
				b.WriteByte('-')
				prevDash = true
			}
		}
		if b.Len() >= maxNoteNameBytes {
			break
		}
	}
	out := strings.Trim(b.String(), "-_.")
	if out == "" {
		return "imported-note"
	}
	return out
}

func normalizeText(s string) string {
	return strings.ToLower(strings.TrimRight(strings.Join(strings.Fields(s), " "), "。.;"))
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strings.TrimSpace(s[:cut])
}

var mdIndexLink = regexp.MustCompile(`^\[[^\]]+\]\([^)]+\.md\)\s*(?:[—–:-]\s*.*)?$`)

// ParseMarkdownMemory extracts candidate memory notes from a Markdown document
// (Claude memory topic files, MEMORY.md, CLAUDE.md, AGENTS.md, GEMINI.md, etc.).
func ParseMarkdownMemory(src Source, kind OriginKind, originPath, content string) []Candidate {
	if !utf8.ValidString(content) {
		return nil
	}
	body, fmName, fmDesc := stripFrontmatter(content)
	baseStem := strings.TrimSuffix(path.Base(strings.ReplaceAll(originPath, "\\", "/")), path.Ext(originPath))
	if fmName != "" && !isSecret("", fmName) {
		baseStem = fmName
	}
	prefix := SanitizeNoteName(string(src) + "-" + baseStem)

	type section struct {
		title string
		lines []string
	}
	var sections []section
	current := section{title: ""}
	inFence := false
	for rawLine := range strings.SplitSeq(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(rawLine)
		if strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if strings.HasPrefix(trimmed, "#") {
			heading := strings.TrimSpace(strings.TrimLeft(trimmed, "#"))
			if len(current.lines) > 0 {
				sections = append(sections, current)
			}
			current = section{title: heading}
			continue
		}
		if trimmed == "" || trimmed == "---" || trimmed == "***" {
			continue
		}
		current.lines = append(current.lines, trimmed)
	}
	if len(current.lines) > 0 {
		sections = append(sections, current)
	}

	var out []Candidate
	seen := make(map[string]bool)
	addCandidate := func(title, text string) {
		text = strings.TrimSpace(text)
		text = strings.Join(strings.Fields(text), " ")
		if utf8.RuneCountInString(text) < minNoteRunes {
			return
		}
		text = truncateUTF8(text, maxNoteTextBytes)
		norm := normalizeText(text)
		if norm == "" || seen[norm] {
			return
		}
		seen[norm] = true
		name := prefix
		if title != "" && !isSecret("", title) {
			name = SanitizeNoteName(prefix + "-" + title)
		} else {
			sum := sha256.Sum256([]byte(norm))
			name = SanitizeNoteName(fmt.Sprintf("%s-%x", prefix, sum[:4]))
		}
		out = append(out, Candidate{
			Source:        src,
			OriginKind:    kind,
			OriginPath:    originPath,
			SuggestedName: name,
			Text:          text,
		})
	}

	// If the document is a small single-topic memory file with frontmatter and
	// no subheadings, keep it as one cohesive note.
	if len(sections) == 1 && sections[0].title == "" && fmDesc != "" && len(sections[0].lines) <= 12 {
		joined := joinReadableLines(sections[0].lines)
		if joined != "" && !strings.Contains(strings.ToLower(baseStem), "memory") {
			addCandidate("", fmDesc+": "+joined)
			return out
		}
	}

	for _, sec := range sections {
		bullets, prose := splitBulletsAndProse(sec.lines)
		if len(prose) > 0 {
			joined := joinReadableLines(prose)
			if sec.title != "" {
				addCandidate(sec.title, sec.title+": "+joined)
			} else {
				addCandidate("", joined)
			}
		}
		if len(bullets) > 0 {
			// Group short bullet lists under their heading; split large lists into items.
			if sec.title != "" && len(bullets) <= 5 {
				joined := strings.Join(bullets, "; ")
				if len(joined)+len(sec.title)+2 <= maxNoteTextBytes {
					addCandidate(sec.title, sec.title+": "+joined)
					continue
				}
			}
			for _, b := range bullets {
				if sec.title != "" {
					addCandidate(sec.title, sec.title+": "+b)
				} else {
					addCandidate("", b)
				}
			}
		}
	}
	return out
}

func stripFrontmatter(content string) (body, name, desc string) {
	s := strings.ReplaceAll(content, "\r\n", "\n")
	if !strings.HasPrefix(s, "---\n") {
		return s, "", ""
	}
	rest := s[4:]
	end := strings.Index(rest, "\n---\n")
	if end < 0 {
		if strings.HasSuffix(rest, "\n---") {
			end = len(rest) - 4
		} else {
			return s, "", ""
		}
	}
	header := rest[:end]
	for line := range strings.SplitSeq(header, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		k = strings.ToLower(strings.TrimSpace(k))
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		switch k {
		case "name":
			name = v
		case "description":
			desc = v
		}
	}
	after := min(end+5, len(rest))
	return rest[after:], name, desc
}

func splitBulletsAndProse(lines []string) (bullets, prose []string) {
	for _, line := range lines {
		if item, ok := cutBullet(line); ok {
			if mdIndexLink.MatchString(item) {
				continue
			}
			if utf8.RuneCountInString(item) >= minNoteRunes {
				bullets = append(bullets, item)
			}
			continue
		}
		if strings.HasPrefix(line, "|") && strings.HasSuffix(line, "|") {
			continue
		}
		prose = append(prose, line)
	}
	return bullets, prose
}

func cutBullet(line string) (string, bool) {
	for _, prefix := range []string{"- ", "* ", "+ ", "• "} {
		if rest, ok := strings.CutPrefix(line, prefix); ok {
			return strings.TrimSpace(rest), true
		}
	}
	// Numbered list: "1. text"
	i := 0
	for i < len(line) && unicode.IsDigit(rune(line[i])) {
		i++
	}
	if i > 0 && i+1 < len(line) && line[i] == '.' && line[i+1] == ' ' {
		return strings.TrimSpace(line[i+2:]), true
	}
	return "", false
}

func joinReadableLines(lines []string) string {
	var parts []string
	for _, l := range lines {
		if l = strings.TrimSpace(l); l != "" {
			parts = append(parts, l)
		}
	}
	return strings.Join(parts, " ")
}

// ExtractFromSessionPrompts scans user prompts from a CLI session and extracts
// durable preferences using hive's core memory.Extract rules.
func ExtractFromSessionPrompts(src Source, originPath string, prompts []string) []Candidate {
	var out []Candidate
	seen := make(map[string]bool)
	for _, prompt := range prompts {
		c, ok := memory.Extract(prompt)
		if !ok {
			continue
		}
		norm := normalizeText(c.Text)
		if norm == "" || seen[norm] {
			continue
		}
		seen[norm] = true
		out = append(out, Candidate{
			Source:        src,
			OriginKind:    OriginSessionPrompt,
			OriginPath:    originPath,
			SuggestedName: SanitizeNoteName(string(src) + "-" + c.Name),
			Text:          c.Text,
		})
	}
	return out
}
