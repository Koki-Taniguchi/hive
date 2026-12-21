package domain

import (
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/policy"
)

func TestDefaultTeamAndOverrides(t *testing.T) {
	team := DefaultTeam()
	if len(team) != 7 {
		t.Fatalf("expected 7 default roles, got %d", len(team))
	}
	for _, r := range team {
		if !r.Valid() {
			t.Errorf("default role invalid: %+v", r)
		}
	}
	orch, ok := RoleByID(team, "orchestrator")
	if !ok || orch.Primary.Provider != "codex" || orch.Primary.Model != "gpt-6.3-astra" || orch.Primary.Effort != policy.EffortXHigh {
		t.Fatalf("orchestrator = %+v", orch)
	}
	comp, ok := RoleByID(team, "compactor")
	if !ok || comp.Primary != orch.Primary {
		t.Fatalf("compactor default should match orchestrator: comp=%+v orch=%+v", comp, orch)
	}
	coding, ok := RoleByID(team, "coding")
	if !ok || coding.Primary.Provider != "agy" || coding.Primary.Model != "gemini-4-neon-high" || coding.Primary.Effort != policy.EffortHigh {
		t.Fatalf("coding = %+v", coding)
	}
	writer, ok := RoleByID(team, "writer")
	if !ok || writer.Primary.Provider != "agy" || writer.Primary.Model != "gemini-4-hydrogen-medium" || writer.Primary.Effort != policy.EffortMedium {
		t.Fatalf("writer = %+v", writer)
	}
	search, ok := RoleByID(team, "search")
	if !ok || search.Primary.Provider != "agy" || search.Primary.Effort != policy.EffortLow || len(search.Fallback) < 3 {
		t.Fatalf("search = %+v", search)
	}
	if _, ok := RoleByID(team, "missing"); ok {
		t.Fatal("missing role should not be found")
	}

	// MemberSpec formatting and validation.
	m := MemberSpec{Provider: "codex"}
	if m.Target() != "codex" || m.String() != "codex" {
		t.Fatalf("member = %q / %q", m.Target(), m.String())
	}
	m2 := MemberSpec{Provider: "claude", Model: "opus", Effort: policy.EffortXHigh}
	if m2.Target() != "claude/opus" || m2.String() != "claude/opus (xhigh)" {
		t.Fatalf("member2 = %q / %q", m2.Target(), m2.String())
	}
	if (RoleSpec{ID: "", Primary: m}).Valid() || (RoleSpec{ID: "x", Primary: m, Fallback: []MemberSpec{{Provider: "bad"}}}).Valid() {
		t.Fatal("invalid role accepted")
	}

	// Settings merge overrides existing roles and appends custom roles.
	s := Settings{
		Defaults: Preferences{
			Team: TeamConfig{Roles: map[string]RoleSpec{
				"coding": {Primary: MemberSpec{Provider: "agy", Model: "gemini-4-neon-xhigh", Effort: policy.EffortXHigh}},
				"custom": {Label: "カスタム", Summary: "特化", Primary: MemberSpec{Provider: "pi", Model: "deepseek/deepseek-chat", Effort: policy.EffortMedium}},
			}},
		},
		Projects: map[string]Preferences{
			"/work/repo": {
				Team: TeamConfig{Roles: map[string]RoleSpec{
					"invalid": {Primary: MemberSpec{Provider: "unknown"}},
				}},
			},
		},
	}
	if err := s.Validate(); err == nil {
		t.Fatal("expected settings validation error for invalid role")
	}
	s.Projects["/work/repo"] = Preferences{
		Team: TeamConfig{Roles: map[string]RoleSpec{
			"review": {Primary: MemberSpec{Provider: "claude", Model: "opus", Effort: policy.EffortMax}},
		}},
	}
	if err := s.Validate(); err != nil {
		t.Fatalf("valid settings rejected: %v", err)
	}
	merged := s.Team("/work/repo")
	cRole, _ := RoleByID(merged, "coding")
	if cRole.Primary.Provider != "agy" || cRole.Label == "" {
		t.Fatalf("coding override lost label or provider: %+v", cRole)
	}
	rRole, _ := RoleByID(merged, "review")
	if rRole.Primary.Effort != policy.EffortMax {
		t.Fatalf("project review override failed: %+v", rRole)
	}
	if _, ok := RoleByID(merged, "custom"); !ok {
		t.Fatal("custom role missing")
	}
	// Invalid override in Team() is skipped defensively even without prior Validate().
	bad := Settings{Defaults: Preferences{Team: TeamConfig{Roles: map[string]RoleSpec{"bad": {Primary: MemberSpec{Provider: "nope"}}}}}}
	if _, ok := RoleByID(bad.Team(""), "bad"); ok {
		t.Fatal("invalid role should be skipped")
	}

	// Overriding orchestrator inherits into compactor unless compactor is explicitly overridden.
	orchOverride := Settings{
		Defaults: Preferences{
			Team: TeamConfig{Roles: map[string]RoleSpec{
				"orchestrator": {Primary: MemberSpec{Provider: "claude", Model: "opus", Effort: policy.EffortHigh}},
			}},
		},
	}
	cInherited, _ := RoleByID(orchOverride.Team(""), "compactor")
	if cInherited.Primary.Provider != "claude" || cInherited.Primary.Model != "opus" {
		t.Fatalf("compactor should inherit orchestrator override: %+v", cInherited)
	}
	orchOverride.Defaults.Team.Roles["compactor"] = RoleSpec{Primary: MemberSpec{Provider: "agy", Model: "gemini-4-hydrogen-low", Effort: policy.EffortLow}}
	cExplicit, _ := RoleByID(orchOverride.Team(""), "compactor")
	if cExplicit.Primary.Provider != "agy" || cExplicit.Primary.Model != "gemini-4-hydrogen-low" {
		t.Fatalf("explicit compactor override ignored: %+v", cExplicit)
	}
}

func TestClassifyRoleAndDelegationRoster(t *testing.T) {
	for _, tc := range []struct {
		prompt string
		plan   bool
		want   string
	}{
		{"設計案を作って", true, "orchestrator"},
		{"このPRの差分をレビューしてバグを見つけて", false, "review"},
		{"READMEと設計書をわかりやすい日本語で書いて", false, "writer"},
		{"auth.go のエラーハンドリングを実装してテスト追加", false, "coding"},
		{"最新の日本のニュース教えて", false, "search"},
		{"Goのスライスとは？", false, "search"},
		{"hello", false, "fast"},
		{"プロジェクト全体の構成を把握しつつ、今後のロードマップとアーキテクチャ方針を整理したいです", false, "orchestrator"},
	} {
		role, reason := ClassifyRole(tc.prompt, tc.plan)
		if role != tc.want || reason == "" {
			t.Errorf("ClassifyRole(%q, %v) = (%q, %q), want %q", tc.prompt, tc.plan, role, reason, tc.want)
		}
	}

	targets, guide := DelegationRoster(DefaultTeam(), "codex", "gpt-6.3-astra")
	for _, want := range []string{"codex/gpt-6.3-astra", "claude/opus", "agy/gemini-4-hydrogen-low", "pi/deepseek/deepseek-chat"} {
		if !strings.Contains(targets, want) {
			t.Errorf("targets missing %q: %s", want, targets)
		}
	}
	if !strings.Contains(guide, "[current]") || !strings.Contains(guide, "delegate_task") {
		t.Fatalf("unexpected guide:\n%s", guide)
	}
}
