// Package skills implements the open Agent Skills (SKILL.md) and AGENTS.md
// specifications so Claude Code, Codex, Antigravity, Pi, and ACP agents share
// one consistent set of project instructions and reusable skills inside hive.
package skills

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	MaxNameBytes        = 64
	MaxDescriptionBytes = 1024
	MaxBodyBytes        = 32 << 10 // 32 KiB per SKILL.md body
	catalogRunes        = 160      // per description; the catalog is sent on every turn
	DefaultAgentsBudget = 16 << 10 // 16 KiB combined AGENTS.md budget
)

// Scope distinguishes project-local definitions from user-global ones.
type Scope string

const (
	ScopeProject Scope = "project"
	ScopeUser    Scope = "user"
)

// Skill represents one parsed Agent Skill (SKILL.md with YAML frontmatter).
type Skill struct {
	Name          string `json:"name"`
	Description   string `json:"description"`
	Scope         Scope  `json:"scope"`
	Source        string `json:"source"`
	Path          string `json:"path"`
	Dir           string `json:"dir,omitempty"`
	License       string `json:"license,omitempty"`
	Compatibility string `json:"compatibility,omitempty"`
	Body          string `json:"body,omitempty"`
}

// InstructionDoc represents one discovered AGENTS.md / AGENTS.override.md file.
type InstructionDoc struct {
	Path    string `json:"path"`
	Scope   Scope  `json:"scope"`
	Kind    string `json:"kind"` // "AGENTS.md" or "AGENTS.override.md"
	Content string `json:"content"`
}

var validSkillName = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

// ValidName checks whether name conforms to the Agent Skills specification:
// lowercase ASCII letters, digits, and single internal hyphens (1-64 chars).
func ValidName(name string) bool {
	if len(name) == 0 || len(name) > MaxNameBytes {
		return false
	}
	return validSkillName.MatchString(name)
}

// ParseSkillMD parses a SKILL.md file containing YAML frontmatter and Markdown
// instructions, merging directory metadata from meta.
func ParseSkillMD(raw string, meta Skill) (Skill, error) {
	if !utf8.ValidString(raw) {
		return Skill{}, errors.New("SKILL.md is not valid UTF-8")
	}
	fields, body, hasFM := parseFrontmatter(raw)
	if !hasFM {
		return Skill{}, errors.New("SKILL.md missing YAML frontmatter")
	}
	out := meta
	if v := strings.TrimSpace(fields["name"]); v != "" {
		out.Name = v
	}
	if !ValidName(out.Name) {
		return Skill{}, fmt.Errorf("invalid skill name %q (must match ^[a-z0-9]+(-[a-z0-9]+)*$)", out.Name)
	}
	desc := strings.TrimSpace(fields["description"])
	if desc == "" {
		return Skill{}, fmt.Errorf("skill %q missing required description in frontmatter", out.Name)
	}
	out.Description = truncateUTF8(strings.Join(strings.Fields(desc), " "), MaxDescriptionBytes)
	out.License = strings.TrimSpace(fields["license"])
	out.Compatibility = strings.TrimSpace(fields["compatibility"])
	out.Body = truncateUTF8(strings.TrimSpace(body), MaxBodyBytes)
	return out, nil
}

func parseFrontmatter(raw string) (fields map[string]string, body string, ok bool) {
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	if !strings.HasPrefix(s, "---\n") {
		return nil, s, false
	}
	rest := s[4:]
	end := strings.Index(rest, "\n---\n")
	afterIdx := end + 5
	if end < 0 {
		if strings.HasSuffix(rest, "\n---") {
			end = len(rest) - 4
			afterIdx = len(rest)
		} else {
			return nil, s, false
		}
	}
	fields = make(map[string]string)
	lines := strings.Split(rest[:end], "\n")
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			continue
		}
		k, v, found := strings.Cut(line, ":")
		if !found {
			continue
		}
		k = strings.ToLower(strings.TrimSpace(k))
		v = strings.TrimSpace(v)
		// Handle YAML block scalars (> / | / >- / |-).
		if v == ">" || v == "|" || v == ">-" || v == "|-" {
			var block []string
			for i+1 < len(lines) && (strings.HasPrefix(lines[i+1], " ") || strings.HasPrefix(lines[i+1], "\t") || strings.TrimSpace(lines[i+1]) == "") {
				i++
				block = append(block, strings.TrimSpace(lines[i]))
			}
			sep := " "
			if strings.HasPrefix(v, "|") {
				sep = "\n"
			}
			fields[k] = strings.TrimSpace(strings.Join(block, sep))
			continue
		}
		fields[k] = trimQuotes(v)
	}
	return fields, rest[afterIdx:], true
}

func trimQuotes(s string) string {
	if len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'')) {
		return s[1 : len(s)-1]
	}
	return s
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

var mentionPattern = regexp.MustCompile(`(?:^|[\s(\[「、。,:])\$([a-z][a-z0-9-]*)`)

// ExtractMentions extracts explicit $skill-name invocations from a user prompt.
// Uppercase shell variables ($HOME, $PATH) and ${VAR} expressions are ignored.
func ExtractMentions(prompt string) []string {
	matches := mentionPattern.FindAllStringSubmatchIndex(prompt, -1)
	var out []string
	seen := make(map[string]bool)
	for _, idx := range matches {
		name := prompt[idx[2]:idx[3]]
		// Reject if immediately followed by an uppercase letter or underscore (e.g. $fooBar, $foo_bar).
		if idx[3] < len(prompt) {
			next := prompt[idx[3]]
			if (next >= 'A' && next <= 'Z') || next == '_' {
				continue
			}
		}
		if !ValidName(name) || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

// ResolveMentions returns the available skills explicitly invoked via $name in prompt.
func ResolveMentions(prompt string, available []Skill) []Skill {
	names := ExtractMentions(prompt)
	if len(names) == 0 || len(available) == 0 {
		return nil
	}
	byName := make(map[string]Skill, len(available))
	for _, s := range available {
		byName[s.Name] = s
	}
	var out []Skill
	for _, name := range names {
		if sk, ok := byName[name]; ok {
			out = append(out, sk)
		}
	}
	return out
}

func escapeXML(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
	return r.Replace(s)
}

// RenderCatalog renders a compact progressive-disclosure catalog of available
// skills (metadata only) following the Agent Skills standard.
func RenderCatalog(available []Skill) string {
	if len(available) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("Available Agent Skills (descriptions are shortened; read SKILL.md when a skill may match the user's task):\n<available_skills>\n")
	for _, s := range available {
		fmt.Fprintf(&b, "  <skill name=%q path=%q>%s</skill>\n", s.Name, escapeXML(s.Path), escapeXML(shorten(s.Description)))
	}
	b.WriteString("</available_skills>")
	return b.String()
}

// shorten keeps the start of a description, which states its purpose.
func shorten(text string) string {
	text = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return ' '
		}
		return r
	}, text)
	runes := []rune(text)
	if len(runes) <= catalogRunes {
		return text
	}
	text = string(runes[:catalogRunes])
	if i := strings.LastIndexByte(text, ' '); i > len(text)/2 {
		text = text[:i]
	}
	return text + "…"
}

// RenderActivated renders the full SKILL.md instructions for explicitly invoked skills.
func RenderActivated(activated []Skill) string {
	if len(activated) == 0 {
		return ""
	}
	var b strings.Builder
	for i, s := range activated {
		if i > 0 {
			b.WriteString("\n\n")
		}
		fmt.Fprintf(&b, "<activated_skill name=%q path=%q>\n%s\n</activated_skill>",
			s.Name, escapeXML(s.Path), s.Body)
	}
	return b.String()
}

// MergeInstructions combines discovered AGENTS.md documents in precedence order
// within maxBytes (defaults to DefaultAgentsBudget when maxBytes <= 0).
func MergeInstructions(docs []InstructionDoc, maxBytes int) string {
	if len(docs) == 0 {
		return ""
	}
	if maxBytes <= 0 {
		maxBytes = DefaultAgentsBudget
	}
	var b strings.Builder
	for _, d := range docs {
		text := strings.TrimSpace(d.Content)
		if text == "" {
			continue
		}
		header := fmt.Sprintf("[%s (%s): %s]\n", d.Kind, d.Scope, d.Path)
		chunk := header + text
		if b.Len() > 0 {
			chunk = "\n\n" + chunk
		}
		if b.Len()+len(chunk) > maxBytes {
			rem := maxBytes - b.Len()
			if rem > len(header)+32 {
				b.WriteString(truncateUTF8(chunk, rem))
			}
			break
		}
		b.WriteString(chunk)
	}
	return strings.TrimSpace(b.String())
}
