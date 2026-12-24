package agent

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Question is deliberately separate from Approval. The adapter owns the
// provider-specific request IDs and can never supply a default answer.
type Question struct {
	Run      string   `json:"run"`
	Origin   string   `json:"origin"`
	Header   string   `json:"header"`
	Text     string   `json:"text"`
	Options  []Option `json:"options"`
	Multiple bool     `json:"multiple,omitempty"`
	Freeform bool     `json:"freeform,omitempty"`
	// Codex can also prompt for authorization of an app tool on this channel.
	ConfirmSend bool `json:"confirm_send,omitempty"`
}

type Option struct {
	Label       string `json:"label"`
	Description string `json:"description"`
}

func plain(s string, max int) bool {
	return len(s) <= max && utf8.ValidString(s) && !strings.ContainsFunc(s, func(r rune) bool {
		return unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r)
	})
}

func (q Question) Valid() bool {
	if strings.TrimSpace(q.Run) == "" || strings.TrimSpace(q.Origin) == "" || strings.TrimSpace(q.Text) == "" ||
		!plain(q.Run, 256) || !plain(q.Origin, 512) || !plain(q.Header, 512) || !utf8.ValidString(q.Text) || len(q.Text) > 16384 ||
		len(q.Options) > 16 || (!q.Freeform && len(q.Options) == 0) {
		return false
	}
	seen := make(map[string]bool)
	for _, o := range q.Options {
		label := strings.TrimSpace(o.Label)
		if label == "" || seen[label] || !plain(o.Label, 512) || !utf8.ValidString(o.Description) || len(o.Description) > 4096 {
			return false
		}
		seen[label] = true
	}
	return true
}

// Check preserves exact option labels. A missing or invalid response skips
// the entire question. Free text cannot be mixed with selected options.
func (q Question) Check(values []string) []string {
	if !q.Valid() || len(values) == 0 || len(values) > 1 && (!q.Multiple || len(values) > len(q.Options)) {
		return nil
	}
	if len(values) == 1 && q.Freeform {
		// The answer can have several lines, unlike a label.
		text := strings.NewReplacer("\n", " ", "\t", " ").Replace(values[0])
		if strings.TrimSpace(text) == "" || !plain(text, 4096) {
			return nil
		}
		return values
	}
	choices := make(map[string]bool, len(q.Options))
	for _, o := range q.Options {
		choices[o.Label] = true
	}
	for _, v := range values {
		if !choices[v] {
			return nil
		}
		delete(choices, v)
	}
	return values
}

func (h Hooks) Answer(q Question) []string {
	if h.Input == nil || !q.Valid() {
		return nil
	}
	return q.Check(h.Input(q))
}
