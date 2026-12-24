package managed

import (
	"reflect"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

func TestLockWithoutDefaultKeepsBuiltIn(t *testing.T) {
	p := Policy{Locked: []string{"provider", "model", "permission_mode"}}
	if err := p.CheckRun(policy.Target{Provider: "codex"}, ""); err != nil || p.Ceiling() != policy.Default {
		t.Fatal(err, p.Ceiling())
	}
	for want, err := range map[string]error{
		"provider is locked to \"codex\"":              p.CheckRun(policy.Target{Provider: "claude"}, ""),
		"model is locked to the default of codex":      p.CheckRun(policy.Target{Provider: "codex", Model: "x"}, ""),
		"permission mode \"auto\" exceeds \"default\"": p.CheckRun(policy.Target{Provider: "codex"}, policy.Auto),
	} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Error(want, err)
		}
	}
	old := Policy{Locked: []string{"model"}, Defaults: Defaults{Provider: "Antigravity", Model: "gemini-4-neon"}}
	if err := old.CheckRun(policy.Target{Provider: "agy", Model: "gemini-4-neon-high"}, ""); err != nil {
		t.Fatal("the effort in an old ID is not another model:", err)
	}
	if err := old.CheckRun(policy.Target{Provider: "agy", Model: "gemini-4-hydrogen"}, ""); err == nil || !strings.Contains(err.Error(), `"gemini-4-neon"`) {
		t.Fatal(err)
	}
}

func userSettings() domain.Settings {
	return domain.Settings{
		Defaults: domain.Preferences{Provider: "codex", Language: "ja", Providers: map[string]domain.ProviderPreferences{
			"claude": {Model: "haiku", Permission: policy.Auto},
		}},
		Projects: map[string]domain.Preferences{"/p": {Provider: "pi", Providers: map[string]domain.ProviderPreferences{
			"claude": {Model: "sonnet", Permission: policy.AcceptEdits},
			"pi":     {Enabled: new(true)},
		}}},
	}
}

func TestApply(t *testing.T) {
	defaults := Defaults{Provider: "claude", Model: "opus", Permission: policy.AcceptEdits}
	choice := func(provider, model string, mode policy.Permission, disabled bool) domain.Choice {
		return domain.Choice{Provider: provider, Model: model, Permission: mode, Disabled: disabled}
	}
	for _, tc := range []struct {
		name, project, provider string
		p                       Policy
		s                       domain.Settings
		want                    domain.Choice
	}{
		{"defaults fill gaps", "", "", Policy{Defaults: defaults}, domain.Settings{}, choice("claude", "opus", policy.AcceptEdits, false)},
		{"the user may differ", "", "claude", Policy{Defaults: defaults}, userSettings(), choice("claude", "haiku", policy.Auto, false)},
		{"the user's CLI", "/p", "", Policy{Defaults: defaults}, userSettings(), choice("pi", "", "", false)},
		{"a mode the CLI lacks", "", "codex", Policy{Defaults: defaults}, domain.Settings{}, choice("codex", "", "", false)},
		{"locks win", "/p", "", Policy{Defaults: defaults, Locked: []string{"provider", "model", "permission_mode"}}, userSettings(), choice("claude", "opus", policy.AcceptEdits, false)},
		{"locked to another CLI", "/p", "pi", Policy{Defaults: defaults, Locked: []string{"provider"}}, userSettings(), choice("pi", "", "", true)},
		{"denied", "/p", "pi", Policy{DeniedProviders: []string{"pi"}}, userSettings(), choice("pi", "", "", true)},
		{"over the limit", "", "claude", Policy{MaxPermission: policy.AcceptEdits}, userSettings(), choice("claude", "haiku", policy.Default, false)},
		{"within the limit", "/p", "claude", Policy{MaxPermission: policy.AcceptEdits}, userSettings(), choice("claude", "sonnet", policy.AcceptEdits, false)},
		{"no stored bypass", "", "claude", Policy{Defaults: Defaults{Permission: policy.Bypass}}, domain.Settings{}, choice("claude", "", "", false)},
		{"no provider named", "/p", "", Policy{MaxPermission: policy.Auto}, userSettings(), choice("pi", "", "", false)},
	} {
		got := tc.p.Apply(tc.s)
		if err := got.Validate(); err != nil {
			t.Error(tc.name, err)
		}
		if v := got.Choose(tc.project, tc.provider); v != tc.want {
			t.Errorf("%s: %+v, want %+v", tc.name, v, tc.want)
		}
	}
	s := userSettings()
	if got := (Policy{Defaults: defaults, Locked: []string{"provider", "model"}}).Apply(s); got.Defaults.Language != "ja" || !reflect.DeepEqual(s, userSettings()) {
		t.Fatal("lost or changed the user's own settings", got, s)
	}
}

func TestLockedModelPinsEveryRole(t *testing.T) {
	s := userSettings()
	s.Projects["/p"] = domain.Preferences{Team: domain.TeamConfig{Roles: map[string]domain.RoleSpec{
		"custom": {Primary: domain.MemberSpec{Provider: "claude", Model: "haiku"}},
	}}}
	p := Policy{Defaults: Defaults{Provider: "claude", Model: "opus"}, Locked: []string{"model"}}
	got := p.Apply(s)
	if err := got.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, project := range []string{"", "/p"} {
		roles := got.Team(project)
		if _, ok := domain.RoleByID(roles, "custom"); ok != (project == "/p") {
			t.Fatal(project, roles)
		}
		for _, role := range roles {
			for _, m := range append([]domain.MemberSpec{role.Primary}, role.Fallback...) {
				if err := p.CheckRun(policy.Target{Provider: m.Provider, Model: m.Model}, ""); err != nil {
					t.Error(project, role.ID, m, err)
				}
			}
		}
	}
}
