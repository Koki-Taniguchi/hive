package domain

import (
	"maps"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/history"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

func TestModelLabelsStayWithinTheirProviderAndProject(t *testing.T) {
	user := map[string]string{"base": "Base", "x": "User"}
	local := map[string]string{"extra": "Custom", "x": "Project"}
	s := Settings{Defaults: Preferences{Providers: map[string]ProviderPreferences{
		"codex": {Models: user, Model: "x"}, "pi": {Models: map[string]string{"x": "Pi"}},
	}}, Projects: map[string]Preferences{"/p": {Providers: map[string]ProviderPreferences{
		"codex": {Models: local},
	}}}}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	got := s.ModelNames("/p", "codex")
	if !maps.Equal(got, map[string]string{"extra": "Custom", "x": "Project", "base": "Base"}) || s.Choose("/p", "codex").Model != "x" {
		t.Fatal(got)
	}
	got["x"] = "mutation"
	if user["x"] != "User" || local["x"] != "Project" || !maps.Equal(s.ModelNames("/q", "codex"), user) || s.ModelNames("/p", "pi")["x"] != "Pi" || len(s.ModelNames("/p", "agy")) != 0 {
		t.Fatal(s)
	}
	local["Default"] = "override"
	if s.Validate() != ErrSettings {
		t.Fatal("overwrote the default placeholder")
	}
}

func TestExactProjectInstructions(t *testing.T) {
	p := Settings{Defaults: Preferences{Instructions: "  global \n"}, Projects: map[string]Preferences{"/p": {Instructions: " project  "}, "/p/other": {Instructions: " nested "}}}
	for path, want := range map[string]string{"/p": "project", "/p/other": "nested", "/p/inside": "", "/prefix": "", "": ""} {
		u, v := p.Instructions(path)
		if p.Validate() != nil || u != "global" || v != want {
			t.Fatal(path, u, v)
		}
	}
	for _, bad := range []string{"/a\xff", "", "relative", "/path/../p", "/p\x00", "/p/"} {
		if (Settings{Projects: map[string]Preferences{bad: {}}}).Validate() == nil {
			t.Fatal(bad)
		}
	}
	for _, s := range []string{"\xff", "\x00", strings.Repeat("q", 8193)} {
		if (Settings{Defaults: Preferences{Instructions: s}}).Validate() == nil || (Settings{Projects: map[string]Preferences{"/p": {Instructions: s}}}).Validate() == nil {
			t.Fatal("invalid instructions")
		}
	}
	if (Settings{Defaults: Preferences{Instructions: strings.Repeat("q", 8192)}}).Validate() != nil {
		t.Fatal("boundary")
	}
}

func TestSettingsProviderBoundaries(t *testing.T) {
	for _, v := range []Preferences{
		{Provider: "unknown"}, {HistoryBudget: history.MinBytes - 1}, {HistoryBudget: history.MaxBytes + 1},
		{Providers: map[string]ProviderPreferences{"antigravity": {}}},
		{Providers: map[string]ProviderPreferences{"codex": {Permission: policy.Bypass}}},
		{Providers: map[string]ProviderPreferences{"pi": {Permission: policy.Auto}}},
		{Providers: map[string]ProviderPreferences{"claude": {Permission: policy.WorkspaceWrite}}},
	} {
		if (Settings{Defaults: v}).Validate() == nil || (Settings{Projects: map[string]Preferences{"/p": v}}).Validate() == nil {
			t.Fatal(v)
		}
	}
	for _, model := range []string{strings.Repeat("m", 257), "-option", "one\ntwo", "\t", "bad\xff"} {
		v := Preferences{Providers: map[string]ProviderPreferences{"pi": {Model: model}}}
		if (Settings{Defaults: v}).Validate() == nil {
			t.Fatal(model)
		}
	}
	s := Settings{Defaults: Preferences{Provider: "pi", HistoryBudget: history.MinBytes, Providers: map[string]ProviderPreferences{"codex": {Model: strings.Repeat("m", 256)}}}, Projects: map[string]Preferences{"/p": {Provider: "claude", HistoryBudget: history.MaxBytes}}}
	if s.Validate() != nil || s.Choose("/p", "") != (Choice{Provider: "claude", HistoryBudget: history.MaxBytes}) || s.Choose("/p/else", "") != (Choice{Provider: "pi", HistoryBudget: history.MinBytes}) || (Settings{}).Choose("/", "") != (Choice{Provider: "codex"}) {
		t.Fatal(s)
	}
}

func TestConfiguresPermissionCoversDefaultsAndExactProject(t *testing.T) {
	set := func(p policy.Permission) Preferences {
		return Preferences{Providers: map[string]ProviderPreferences{"claude": {Model: "opus", Permission: p}}}
	}
	if (Settings{Defaults: set("")}).ConfiguresPermission("/a") {
		t.Fatal("a model choice is not a permission choice")
	}
	if !(Settings{Defaults: set(policy.Default)}).ConfiguresPermission("/a") {
		t.Fatal("explicit default ignored")
	}
	local := Settings{Projects: map[string]Preferences{"/a": set(policy.Auto)}}
	if !local.ConfiguresPermission("/a") || local.ConfiguresPermission("/a/child") {
		t.Fatal("project setting must match exactly")
	}
}

func TestSettingsChoosePerProviderAndField(t *testing.T) {
	on, off := true, false
	for _, enabled := range []*bool{nil, &on, &off} {
		for _, override := range []policy.Permission{"", policy.Default, policy.WorkspaceWrite} {
			for _, model := range []string{"", "local"} {
				settings := Settings{Defaults: Preferences{Provider: "claude", HistoryBudget: 1234, Providers: map[string]ProviderPreferences{
					"codex":  {Model: "default", Permission: policy.Auto, Enabled: &off},
					"claude": {Model: "sonnet", Permission: policy.AcceptEdits},
					"agy":    {Enabled: &off},
				}}, Projects: map[string]Preferences{"/p": {Provider: "codex", Providers: map[string]ProviderPreferences{"codex": {Model: model, Permission: override, Enabled: enabled}}}}}
				if settings.Validate() != nil {
					t.Fatal(settings)
				}
				want := Choice{Provider: "codex", Model: "default", Permission: policy.Auto, Disabled: enabled != &on, HistoryBudget: 1234}
				if override != "" {
					want.Permission = override
				}
				if model != "" {
					want.Model = model
				}
				if got := settings.Choose("/p", ""); got != want {
					t.Fatal(want, got)
				}
				for name, other := range map[string]Choice{
					"claude":      {Provider: "claude", Model: "sonnet", Permission: policy.AcceptEdits, HistoryBudget: 1234},
					"pi":          {Provider: "pi", HistoryBudget: 1234},
					"antigravity": {Provider: "agy", Disabled: true, HistoryBudget: 1234},
				} {
					if got := settings.Choose("/p", name); got != other {
						t.Fatal(got, other)
					}
				}
			}
		}
	}
}

func TestSettingsLanguageValidationAndResolution(t *testing.T) {
	for _, valid := range []string{"", "none", "ja", "en", "zh", "ko", "es", "fr", "de", "pt"} {
		s := Settings{Defaults: Preferences{Language: valid}, Projects: map[string]Preferences{"/p": {Language: valid}}}
		if err := s.Validate(); err != nil {
			t.Fatalf("valid language %q rejected: %v", valid, err)
		}
	}
	for _, bad := range []string{"jp", "JA", "NONE", "ja ", "unknown", "en-US"} {
		if (Settings{Defaults: Preferences{Language: bad}}).Validate() != ErrSettings {
			t.Fatalf("bad default language %q accepted", bad)
		}
		if (Settings{Projects: map[string]Preferences{"/p": {Language: bad}}}).Validate() != ErrSettings {
			t.Fatalf("bad project language %q accepted", bad)
		}
	}

	s := Settings{
		Defaults: Preferences{Language: "ja"},
		Projects: map[string]Preferences{
			"/en":   {Language: "en"},
			"/off":  {Language: "none"},
			"/same": {Provider: "claude"},
		},
	}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	if got, ok := s.Language("/en"); !ok || got.Code != "en" {
		t.Fatalf("/en = (%+v, %v)", got, ok)
	}
	if got, ok := s.Language("/off"); ok || got.Code != "" {
		t.Fatalf("/off = (%+v, %v)", got, ok)
	}
	if got, ok := s.Language("/same"); !ok || got.Code != "ja" {
		t.Fatalf("/same = (%+v, %v)", got, ok)
	}
	if got, ok := s.Language("/en/child"); !ok || got.Code != "ja" {
		t.Fatalf("/en/child = (%+v, %v)", got, ok)
	}
	if got, ok := (Settings{}).Language("/any"); ok || got.Code != "" {
		t.Fatalf("empty = (%+v, %v)", got, ok)
	}
	if got, ok := (Settings{Defaults: Preferences{Language: "none"}, Projects: map[string]Preferences{"/ko": {Language: "ko"}}}).Language("/ko"); !ok || got.Code != "ko" {
		t.Fatalf("project override over none = (%+v, %v)", got, ok)
	}
}
