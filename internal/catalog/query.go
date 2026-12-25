package catalog

import (
	"errors"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// imageLabel is an image in a prompt. Its path would fill the whole title.
var imageLabel = regexp.MustCompile(`\[(#Image\d+):/(?:\\.|[\w@%+=:,./\x{80}-\x{10FFFF}-])*\.(?i:png|jpe?g|gif|webp)\]`)

// Title produces a short local label without sending content to another CLI.
func Title(text string) string {
	text = imageLabel.ReplaceAllString(text, "[$1]")
	var b []rune
	space := false
	for _, r := range text {
		if unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			space = len(b) > 0
			continue
		}
		if space {
			b = append(b, ' ')
			space = false
		}
		b = append(b, r)
		if len(b) > 72 {
			return strings.TrimSpace(string(b[:71])) + "…"
		}
	}
	return string(b)
}

func ValidateTitle(text string) error {
	if !utf8.ValidString(text) || utf8.RuneCountInString(text) > 120 || strings.TrimSpace(text) == "" {
		return errors.New("use 1 to 120 visible UTF-8 characters for a thread title")
	}
	for _, r := range text {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return errors.New("title contains control characters")
		}
	}
	return nil
}

type Query struct {
	State   string `json:"state,omitempty"`
	Project string `json:"project,omitempty"`
	Text    string `json:"text,omitempty"`
	Exact   bool   `json:"exact,omitempty"`
}

func (q Query) Validate() error {
	if q.Text != "" && (!utf8.ValidString(q.Text) || strings.TrimSpace(q.Text) == "" || len(q.Text) > 4096) {
		return errors.New("use 1 to 4096 bytes of UTF-8 search text")
	}
	switch q.State {
	case "", "all", "active", "running", "pinned", "snoozed", "settled", "archived":
		return nil
	}
	return errors.New("invalid thread state")
}

func (q Query) Includes(p Position, project string, running bool) bool {
	if q.Project != "" && q.Project != project {
		return false
	}
	if q.Text != "" && p.Section == Archived {
		return false
	}
	switch q.State {
	case "all":
		return true
	case "pinned":
		return p.Pinned && p.Section == Active
	case "running":
		return running
	case "active":
		return p.Section == Active
	case "":
		return p.Section == Active || q.Text != ""
	default:
		return string(p.Section) == q.State
	}
}

func (q Query) Matches(fields ...string) bool {
	if q.Text == "" {
		return true
	}
	needle := strings.ToLower(q.Text)
	for _, field := range fields {
		if q.Exact {
			if field == q.Text {
				return true
			}
		} else if strings.Contains(strings.ToLower(field), needle) {
			return true
		}
	}
	return false
}
