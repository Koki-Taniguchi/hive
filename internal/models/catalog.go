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
	Default           = "Default"
	MaxOptions        = 1024
	MaxLabels         = 64
	MaxCatalogOptions = 1 + MaxOptions + 2*MaxLabels // default, CLI, profile, project
)

// Providers lists the built-in CLIs with model discovery in picker order.
func Providers() []string {
	return []string{"codex", "claude", "agy", "pi"}
}

type Option struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	// nil means the provider did not report its levels. An explicit empty
	// list means the model has no adjustable reasoning effort.
	Efforts []string `json:"efforts,omitzero"`
}

// Scope excludes project and model choices. A refresh uses only the
// account-level settings of the selected command.
type Scope struct {
	Provider string
	Profile  string
}

// Check records the last completed metadata probe, including failures. It
// lives separately from the last usable snapshot and carries no CLI output.
type Check struct {
	Finished time.Time `json:"finished"`
	Revision string    `json:"revision"`
	Result   string    `json:"result"`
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

func (o Option) Valid() bool {
	if !ValidID(o.ID) || !validField(o.Label) || len(o.Efforts) > 32 {
		return false
	}
	for i, v := range o.Efforts {
		if v == "" || len(v) > 32 || strings.Trim(v, "abcdefghijklmnopqrstuvwxyz0123456789_-") != "" || slices.Contains(o.Efforts[:i], v) {
			return false
		}
	}
	return true
}

func ValidLabels(overrides map[string]string) bool {
	if len(overrides) > MaxLabels {
		return false
	}
	for id, label := range overrides {
		if id == Default || !(Option{ID: id, Label: label}).Valid() {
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
		if o.ID == Default || !o.Valid() || seen[o.ID] {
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
		return []Option{{ID: "gpt-6.3-astra", Label: "GPT-6.3-Astra"}, {ID: "gpt-6.0-luna", Label: "GPT-6.0-Luna"}, {ID: "gpt-6.2-sol", Label: "GPT-6.2-Sol"}, {ID: "gpt-6.2-astra", Label: "GPT-6.2-Astra"}}
	case "claude":
		return []Option{
			{ID: "claude-opus-5-6", Label: "Opus 5.6"},
			{ID: "claude-fable-5-2", Label: "Fable 5.2"},
			{ID: "claude-sonnet-5-6", Label: "Sonnet 5.6"},
			{ID: "claude-haiku-5-5", Label: "Haiku 5.5"},
		}
	case "agy":
		return []Option{
			{ID: "gemini-4-neon", Label: "Gemini 4 Neon", Efforts: []string{"low", "medium", "high", "xhigh"}},
			{ID: "gemini-4-carbon", Label: "Gemini 4 Carbon", Efforts: []string{"low", "medium", "high"}},
			{ID: "gemini-4-hydrogen", Label: "Gemini 4 Hydrogen", Efforts: []string{"low", "medium", "high", "xhigh"}},
			{ID: "gemini-helium", Label: "Gemini Helium", Efforts: []string{"low", "medium", "high", "xhigh"}},
		}
	case "pi":
		return []Option{{ID: "deepseek/deepseek-chat", Label: "DeepSeek (Self-host)"}, {ID: "anthropic/claude-sonnet-4-6", Label: "Claude Sonnet 4.6"}, {ID: "openai/gpt-5.4", Label: "GPT-5.4"}}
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
	out.Options = []Option{{ID: Default, Label: "Provider default"}}
	extra := maps.Clone(labels)
	if provider == "agy" {
		s.Options = agyFamilies(s.Options, extra)
	}
	for _, o := range s.Options {
		if label, ok := extra[o.ID]; ok {
			o.Label = label
			delete(extra, o.ID)
		}
		o.Efforts = slices.Clone(o.Efforts)
		out.Options = append(out.Options, o)
	}
	for _, id := range slices.Sorted(maps.Keys(extra)) {
		out.Options = append(out.Options, Option{ID: id, Label: extra[id]})
	}
	return out
}
