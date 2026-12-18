// Package models builds a picker without starting an agent or reading files.
package models

import (
	"maps"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	Default    = "Default"
	MaxOptions = 1024
)

type Option struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// Scope excludes project and model choices. A refresh uses only the
// account-level settings of the selected command.
type Scope struct {
	Provider string
	Profile  string
}

// Snapshot contains only public picker values from one CLI profile. A
// user's labels and any selection are resolved separately on every read.
type Snapshot struct {
	At      time.Time `json:"at,omitzero"`
	Options []Option  `json:"options"`
}

type Catalog struct {
	Provider string    `json:"provider"`
	Source   string    `json:"source"`
	Refresh  string    `json:"refresh,omitempty"`
	At       time.Time `json:"at,omitzero"`
	Options  []Option  `json:"options"`
}

func validField(s string) bool {
	return s != "" && len(s) <= 256 && utf8.ValidString(s) && s == strings.TrimSpace(s) &&
		!strings.ContainsFunc(s, func(r rune) bool {
			return unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r)
		})
}

// ValidID permits vendor-qualified Pi IDs and names with embedded spaces.
func ValidID(id string) bool {
	return validField(id) && !strings.HasPrefix(id, "-")
}

func validOption(o Option) bool {
	return o.ID != Default && ValidID(o.ID) && validField(o.Label)
}

func ValidLabels(overrides map[string]string) bool {
	if len(overrides) > 64 {
		return false
	}
	for id, label := range overrides {
		if !validOption(Option{id, label}) {
			return false
		}
	}
	return true
}

// Reject a partial or ambiguous refresh as a whole. Keep the previous
// snapshot usable until we have a complete, nonempty replacement.
func (s Snapshot) Valid() bool {
	if s.At.IsZero() || len(s.Options) == 0 || len(s.Options) > MaxOptions {
		return false
	}
	seen := make(map[string]bool)
	for _, o := range s.Options {
		if !validOption(o) || seen[o.ID] {
			return false
		}
		seen[o.ID] = true
	}
	return true
}

// Bundled options are examples. A successful refresh replaces them so a
// retired or unavailable model does not persist as an advertised choice.
func bundled(provider string) []Option {
	switch provider {
	case "codex":
		return []Option{{"gpt-6.3-astra", "GPT-6.3-Astra"}, {"gpt-6.0-luna", "GPT-6.0-Luna"}, {"gpt-6.2-sol", "GPT-6.2-Sol"}, {"gpt-6.2-astra", "GPT-6.2-Astra"}}
	case "claude":
		return []Option{{"opus", "Opus"}, {"fable", "Fable"}, {"sonnet", "Sonnet"}, {"haiku", "Haiku"}}
	case "agy":
		return []Option{
			{"gemini-4-neon-high", "Gemini 4 Neon (High)"},
			{"gemini-4-neon-xhigh", "Gemini 4 Neon (XHigh)"},
			{"gemini-4-hydrogen-medium", "Gemini 4 Hydrogen (Medium)"},
			{"gemini-4-hydrogen-low", "Gemini 4 Hydrogen (Low)"},
			{"gemini-4-carbon-high", "Gemini 4 Carbon (High)"},
		}
	case "pi":
		return []Option{{"deepseek/deepseek-chat", "DeepSeek (Self-host)"}, {"anthropic/claude-sonnet-4-6", "Claude Sonnet 4.6"}, {"openai/gpt-5.4", "GPT-5.4"}}
	}
	return nil
}

// Build preserves provider order, appends configured IDs in stable order
// and keeps the explicit "use CLI default" option separate from model IDs.
func Build(provider string, s Snapshot, labels map[string]string) Catalog {
	out := Catalog{Provider: provider, Source: "cache"}
	if s.Valid() {
		out.At = s.At
	} else {
		out.Source = "bundled"
		s.Options = bundled(provider)
	}
	out.Options = []Option{{Default, "Provider default"}}
	extra := maps.Clone(labels)
	for _, o := range s.Options {
		if label, ok := extra[o.ID]; ok {
			o.Label = label
			delete(extra, o.ID)
		}
		out.Options = append(out.Options, o)
	}
	for _, id := range slices.Sorted(maps.Keys(extra)) {
		out.Options = append(out.Options, Option{id, extra[id]})
	}
	return out
}
