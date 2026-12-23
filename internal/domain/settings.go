package domain

import (
	"errors"
	"maps"
	"strings"
	"unicode/utf8"

	"github.com/Koki-Taniguchi/hive/internal/models"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

// Settings comes only from the user's private profile. Repository files,
// imported transcripts and agent-authored memory cannot update it.
type Settings struct {
	Defaults Preferences            `json:"defaults"`
	Projects map[string]Preferences `json:"projects,omitempty"`
}

type Preferences struct {
	Instructions  string                         `json:"instructions,omitempty"`
	Provider      string                         `json:"provider,omitempty"`
	Language      string                         `json:"language,omitempty"`
	HistoryBudget int                            `json:"history_budget,omitempty"`
	Providers     map[string]ProviderPreferences `json:"providers,omitempty"`
	Team          TeamConfig                     `json:"team"`
}

type ProviderPreferences struct {
	Models     map[string]string `json:"models,omitempty"`
	Model      string            `json:"model,omitempty"`
	Permission policy.Permission `json:"permission_mode,omitempty"`
	Enabled    *bool             `json:"enabled,omitempty"`
}

type Choice struct {
	Provider      string
	Model         string
	Permission    policy.Permission
	Disabled      bool
	HistoryBudget int
}

var ErrSettings = errors.New("invalid user settings")

func (s Settings) Validate() error {
	if !s.Defaults.valid() {
		return ErrSettings
	}
	for path, v := range s.Projects {
		if !ValidProject(path) || !v.valid() {
			return ErrSettings
		}
	}
	return nil
}

func (v Preferences) valid() bool {
	text := v.Instructions
	if len(text) > 8192 || !utf8.ValidString(text) || strings.ContainsRune(text, 0) || v.Provider != "" && !known(v.Provider) {
		return false
	}
	if v.Language != "" && v.Language != "none" {
		if lang, ok := LanguageByCode(v.Language); !ok || lang.Code != v.Language {
			return false
		}
	}
	if _, err := HistoryBudget(v.HistoryBudget); err != nil {
		return false
	}
	for name, p := range v.Providers {
		if !known(name) || p.Permission == policy.Bypass || p.Permission.Validate(name) != nil {
			return false
		}
		if ValidateModel(p.Model) != nil || !models.ValidLabels(p.Models) {
			return false
		}
	}
	for id, r := range v.Team.Roles {
		r.ID = id
		if !r.Valid() {
			return false
		}
	}
	return true
}

func known(name string) bool {
	return name == "codex" || name == "claude" || name == "pi" || name == "agy"
}

// Choose resolves the provider before looking up its settings. A model or
// permission associated with a different provider can never be inherited.
func (s Settings) Choose(project, provider string) Choice {
	local := s.Projects[project]
	if provider == "" {
		provider = local.Provider
	}
	if provider == "" {
		provider = s.Defaults.Provider
	}
	provider = policy.CanonicalProvider(provider)
	if provider == "" {
		provider = "codex"
	}
	result := Choice{Provider: provider}
	for _, scope := range []Preferences{s.Defaults, local} {
		if scope.HistoryBudget != 0 {
			result.HistoryBudget = scope.HistoryBudget
		}
		p := scope.Providers[provider]
		if p.Enabled != nil {
			result.Disabled = !*p.Enabled
		}
		if p.Model != "" {
			result.Model = p.Model
		}
		if p.Permission != "" {
			result.Permission = p.Permission
		}
	}
	return result
}

// ConfiguresPermission reports whether any CLI has a permission mode for this
// project, including an explicit default. Turns can move between CLIs, so a
// single choice is enough to keep built-in defaults from overriding it.
func (s Settings) ConfiguresPermission(project string) bool {
	for _, scope := range []Preferences{s.Defaults, s.Projects[project]} {
		for _, p := range scope.Providers {
			if p.Permission != "" {
				return true
			}
		}
	}
	return false
}

// ModelNames lets project labels override user labels without modifying
// the settings or changing the IDs sent to the provider.
func (s Settings) ModelNames(project, provider string) map[string]string {
	labels := make(map[string]string)
	maps.Copy(labels, s.Defaults.Providers[provider].Models)
	maps.Copy(labels, s.Projects[project].Providers[provider].Models)
	return labels
}

// Instructions does not consult parent directories. Worktrees inherit the
// selected project's exact key, even though the command runs elsewhere.
func (s Settings) Instructions(project string) (string, string) {
	return strings.TrimSpace(s.Defaults.Instructions), strings.TrimSpace(s.Projects[project].Instructions)
}

// Language resolves the reasoning translation language for project.
// Defaults apply first; a non-empty project value overrides, and "none" or
// empty disables translation.
func (s Settings) Language(project string) (Language, bool) {
	code := s.Defaults.Language
	if local := s.Projects[project].Language; local != "" {
		code = local
	}
	if code == "" || code == "none" {
		return Language{}, false
	}
	return LanguageByCode(code)
}
