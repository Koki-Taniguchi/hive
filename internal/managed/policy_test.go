package managed

import (
	"errors"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/policy"
)

func TestParseAndEnforceManagedPolicy(t *testing.T) {
	raw := `{
		"version": 1,
		"defaults": {"provider": "claude", "model": "opus", "permission_mode": "acceptEdits"},
		"locked": ["provider", "telemetry"],
		"max_permission": "auto",
		"allow_relay": false,
		"allow_webhooks": false,
		"allow_worktree_commands": false,
		"allow_telemetry": false,
		"allow_updates": true,
		"allowed_providers": ["claude", "codex"],
		"denied_providers": ["pi"]
	}`
	p, err := Parse([]byte(raw))
	if err != nil {
		t.Fatalf("Parse valid policy: %v", err)
	}
	if p.RelayAllowed() || p.WebhooksAllowed() || p.WorktreeCommandsAllowed() || p.TelemetryAllowed() || !p.UpdatesAllowed() {
		t.Fatal("unexpected boolean policy flags")
	}

	// Default zero policy allows everything when nil.
	empty := Policy{Version: 1}
	if !empty.RelayAllowed() || !empty.WebhooksAllowed() || !empty.WorktreeCommandsAllowed() || !empty.TelemetryAllowed() || !empty.UpdatesAllowed() {
		t.Fatal("nil flags should default to true")
	}

	// Permission enforcement.
	if got, err := p.EnforcePermission(""); err != nil || got != policy.AcceptEdits {
		t.Fatalf("empty requested permission = (%q, %v), want acceptEdits", got, err)
	}
	if got, err := empty.EnforcePermission(""); err != nil || got != policy.Default {
		t.Fatalf("empty policy default = (%q, %v), want default", got, err)
	}
	if got, err := p.EnforcePermission(policy.Auto); err != nil || got != policy.Auto {
		t.Fatalf("auto permission = (%q, %v), want auto", got, err)
	}
	if _, err := p.EnforcePermission(policy.Bypass); !errors.Is(err, ErrPolicyViolation) {
		t.Fatalf("expected ErrPolicyViolation for bypass > auto, got %v", err)
	}
	if _, err := p.EnforcePermission("bogus"); !errors.Is(err, ErrPolicyViolation) {
		t.Fatalf("expected ErrPolicyViolation for unknown permission, got %v", err)
	}

	// Provider checks.
	if err := p.CheckProvider(""); err != nil {
		t.Fatalf("empty provider should pass: %v", err)
	}
	if err := p.CheckProvider("Claude"); err != nil {
		t.Fatalf("allowed provider failed: %v", err)
	}
	if err := p.CheckProvider("pi"); !errors.Is(err, ErrPolicyViolation) {
		t.Fatalf("denied provider = %v, want ErrPolicyViolation", err)
	}
	if err := p.CheckProvider("agy"); !errors.Is(err, ErrPolicyViolation) {
		t.Fatalf("unlisted provider = %v, want ErrPolicyViolation", err)
	}
	for _, name := range []string{"agy", "Antigravity"} {
		alias := Policy{AllowedProviders: []string{"agy"}, DeniedProviders: []string{name}}
		for _, provider := range []string{"agy", "antigravity"} {
			if err := alias.CheckProvider(provider); !errors.Is(err, ErrPolicyViolation) {
				t.Fatalf("deny %s failed for %s: %v", name, provider, err)
			}
		}
	}

	// Locked field merging.
	eff := p.EffectiveSettings(map[string]string{
		"provider":        "codex", // locked!
		"model":           "sonnet",
		"permission_mode": "auto",
	})
	if eff["provider"] != "claude" || eff["model"] != "sonnet" || eff["permission_mode"] != "auto" {
		t.Fatalf("unexpected effective settings: %#v", eff)
	}
}

func TestParseFailuresAndTemplates(t *testing.T) {
	badInputs := []string{
		"",
		"null",
		"{bad json",
		`{"version":1}{"extra":true}`,
		`{"version":1,"unknown_field":true}`,
		`{"version":2}`,
		`{"version":1,"max_permission":"bogus"}`,
		`{"version":1,"defaults":{"permission_mode":"bogus"}}`,
		`{"version":1,"locked":["bogus"]}`,
		`{"version":1,"allowed_providers":[""]}`,
		`{"version":1,"denied_providers":[" "]}`,
		`{"version":1,"defaults":{"provider":"unknown"}}`,
		`{"version":1,"defaults":{"model":"-bad"}}`,
		`{"version":1,"max_permission":"default","defaults":{"permission_mode":"auto"}}`,
		`{"version":1,"denied_providers":["claude"],"defaults":{"provider":"claude"}}`,
	}
	for i, raw := range badInputs {
		if _, err := Parse([]byte(raw)); !errors.Is(err, ErrInvalidPolicy) {
			t.Errorf("case %d (%s): got %v, want ErrInvalidPolicy", i, raw, err)
		}
	}

	if permissionRank("unknown") <= permissionRank(policy.Bypass) {
		t.Fatal("unknown permission must rank above bypass")
	}

	for _, profile := range []string{"", "standard", "strict", "enterprise"} {
		tmpl, err := RenderTemplate(profile)
		if err != nil {
			t.Fatalf("RenderTemplate(%q): %v", profile, err)
		}
		if _, err := Parse([]byte(tmpl)); err != nil {
			t.Fatalf("template %q failed Parse: %v\n%s", profile, err, tmpl)
		}
	}
	if _, err := RenderTemplate("bogus"); err == nil || !strings.Contains(err.Error(), "unknown policy template") {
		t.Fatalf("expected error for unknown template, got %v", err)
	}
}
