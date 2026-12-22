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
	if !ok || coding.Primary.Provider != "agy" || coding.Primary.Model != "gemini-4-neon" || coding.Primary.Effort != policy.EffortHigh {
		t.Fatalf("coding = %+v", coding)
	}
	writer, ok := RoleByID(team, "writer")
	if !ok || writer.Primary.Provider != "agy" || writer.Primary.Model != "gemini-4-hydrogen" || writer.Primary.Effort != policy.EffortMedium {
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
	if cExplicit.Primary.Provider != "agy" || cExplicit.Primary.Model != "gemini-4-hydrogen" {
		t.Fatalf("explicit compactor override ignored: %+v", cExplicit)
	}
}

func TestTeamReadsOldModelsWithoutMutatingSettings(t *testing.T) {
	primary := MemberSpec{Provider: "agy", Model: "gemini-4-carbon-high"}
	backup := MemberSpec{Provider: "agy", Model: "gemini-4-neon-medium", Effort: policy.EffortLow}
	var s Settings
	s.Defaults.Team.Roles = map[string]RoleSpec{
		"coding": {Primary: primary, Fallback: []MemberSpec{backup}},
	}
	got, ok := RoleByID(s.Team(""), "coding")
	if !ok || got.Primary.Model != "gemini-4-carbon" || got.Primary.Effort != policy.EffortHigh ||
		len(got.Fallback) != 1 || got.Fallback[0].Model != "gemini-4-neon" || got.Fallback[0].Effort != policy.EffortLow {
		t.Fatal(got)
	}
	if raw := s.Defaults.Team.Roles["coding"]; raw.Primary != primary || raw.Fallback[0] != backup {
		t.Fatal("changed saved settings", raw)
	}
}

func TestClassifyRoleSupervisorDefault(t *testing.T) {
	for _, tc := range []struct {
		prompt     string
		plan       bool
		wantRole   string
		wantReason string
	}{
		{"設計案を作って", true, "orchestrator", "plan mode"},
		{"このPRの差分をレビューしてバグを見つけて", false, "orchestrator", "supervisor"},
		{"READMEと設計書をわかりやすい日本語で書いて", false, "orchestrator", "supervisor"},
		{"auth.go のエラーハンドリングを実装してテスト追加", false, "orchestrator", "supervisor"},
		{"PR作って", false, "orchestrator", "supervisor"},
		{"CI落ちてるの見て", false, "orchestrator", "supervisor"},
		{"プロジェクト全体の構成を把握しつつ、今後のロードマップとアーキテクチャ方針を整理したいです", false, "orchestrator", "supervisor"},
		// Pure trivial greetings -> fast.
		{"hello", false, "fast", "quick chat"},
		{"こんにちは！", false, "fast", "quick chat"},
		// Simple standalone read-only web lookups -> search.
		{"最新の日本のニュース教えて", false, "search", "research & web"},
		{"最新のAIニュースを調べて", false, "search", "research & web"},
		{"今日の東京の天気は？", false, "search", "research & web"},
		{"Bitcoin price", false, "search", "research & web"},
		{"lookup Tokyo weather", false, "search", "research & web"},
		{"look up USD JPY exchange rate", false, "search", "research & web"},
		{"search AI news", false, "search", "research & web"},
		{"Kubernetesとは？", false, "search", "research & web"},
		// Disqualified web lookups (coding, debug, review, writing, repo, multi-step, long, multiline) -> orchestrator.
		{"search latest Go release", false, "orchestrator", "supervisor"},
		{"Goのスライスとは？", false, "orchestrator", "supervisor"},
		{"auth.go のエラーを調べて", false, "orchestrator", "supervisor"},
		{"CI落ちてる原因を調査して直して", false, "orchestrator", "supervisor"},
		{"gitの最新コミットを調べて", false, "orchestrator", "supervisor"},
		{"このPRをレビューして調べて", false, "orchestrator", "supervisor"},
		{"テストエラーを調査して", false, "orchestrator", "supervisor"},
		{"タスクを分解して調べて", false, "orchestrator", "supervisor"},
		{"READMEの最新仕様を書いて", false, "orchestrator", "supervisor"},
		{"fix the bug and search docs", false, "orchestrator", "supervisor"},
		{"refactor and implement search", false, "orchestrator", "supervisor"},
		{"最新のニュースを調べて\nさらに整理して", false, "orchestrator", "supervisor"},
		{strings.Repeat("あ", 115) + "のニュース教えて", false, "orchestrator", "supervisor"},
	} {
		role, reason := ClassifyRole(tc.prompt, tc.plan)
		if role != tc.wantRole || reason != tc.wantReason {
			t.Errorf("ClassifyRole(%q, %v) = (%q, %q), want (%q, %q)", tc.prompt, tc.plan, role, reason, tc.wantRole, tc.wantReason)
		}
	}

	// Explicit model/role requests, continuation semantics, and fallback behavior.
	roles := DefaultTeam()
	for _, tc := range []struct {
		prompt     string
		prevRole   string
		continuing bool
		wantRole   string
		wantReason string
	}{
		{"Astraに任せて", "fast", true, "orchestrator", "requested astra"},
		{"Astraで", "coding", true, "orchestrator", "requested astra"},
		{"オーケストレーターにお願い", "", false, "orchestrator", "requested オーケストレーター"},
		{"Neonに任せて", "orchestrator", true, "coding", "requested neon"},
		{"Neonで書いて", "orchestrator", true, "coding", "requested neon"},
		{"Opusに任せて", "", false, "coding", "requested opus"},
		{"Haikuで", "orchestrator", true, "fast", "requested haiku"},
		{"Haikuでいいよ", "orchestrator", true, "fast", "requested haiku"},
		{"Codexに任せて", "fast", true, "orchestrator", "requested codex"},
		{"Claudeに任せて", "fast", true, "coding", "requested claude"},
		{"Agyに任せて", "fast", true, "coding", "requested agy"},
		{"Piに任せて", "fast", true, "search", "requested pi"},
		{"catastropheについて", "", false, "orchestrator", "supervisor"},
		{"いまどう？", "", false, "orchestrator", "supervisor"},
		{"すすめて", "orchestrator", true, "orchestrator", "continuing orchestrator"},
		{"すすめて", "coding", true, "coding", "continuing coding"},
		{"すすめて", "fast", true, "orchestrator", "supervisor"},
		{"すすめて", "search", true, "orchestrator", "supervisor"},
		{"すすめて", "", true, "orchestrator", "supervisor"},
		{"すすめて", "", false, "orchestrator", "supervisor"},
		{"1", "fast", true, "orchestrator", "supervisor"},
		{"2でお願い", "fast", true, "orchestrator", "supervisor"},
		{"こんにちは！", "", false, "fast", "quick chat"},
		{"ありがとう。", "fast", true, "fast", "quick chat"},
		{"ありがとう。", "orchestrator", true, "orchestrator", "continuing orchestrator"},
		{"ありがとう。", "coding", true, "coding", "continuing coding"},
		{"最新のニュース教えて", "fast", true, "search", "research & web"},
		{"今日の天気も教えて", "search", true, "search", "research & web"},
		{"最新のニュース教えて", "orchestrator", true, "orchestrator", "continuing orchestrator"},
		{"最新のニュース教えて", "coding", true, "coding", "continuing coding"},
		{"テストも通して", "coding", true, "coding", "continuing coding"},
		{"auth.goを直して", "search", true, "orchestrator", "supervisor"},
		{"", "", false, "orchestrator", "supervisor"},
	} {
		got, reason := ClassifyRoleInContext(roles, tc.prompt, false, tc.prevRole, tc.continuing)
		if got != tc.wantRole || reason != tc.wantReason {
			t.Errorf("ClassifyRoleInContext(%q, prev=%q, cont=%v) = (%q, %q), want (%q, %q)", tc.prompt, tc.prevRole, tc.continuing, got, reason, tc.wantRole, tc.wantReason)
		}
	}

	// Custom roles without matching primary model/provider fall back cleanly.
	minimal := []RoleSpec{{ID: "compactor", Primary: MemberSpec{Provider: "codex", Model: "gpt-6.3-astra"}}}
	if got, _ := ClassifyRoleInContext(minimal, "Astraに任せて", false, "", false); got != "orchestrator" {
		t.Fatalf("fallback model role = %q, want orchestrator", got)
	}
	if got, _ := ClassifyRoleInContext(minimal, "Codexに任せて", false, "", false); got != "orchestrator" {
		t.Fatalf("fallback provider role = %q, want orchestrator", got)
	}
	// Long non-delegation prompt mentioning a model name inside another word does not hijack routing.
	longPrompt := "これは長い相談でcatastropheについて話しているが、全体的な構成と今後の進め方と運用方針を落ち着いて検討したいと思っています"
	if got, _ := ClassifyRoleInContext(roles, longPrompt, false, "", false); got != "orchestrator" {
		t.Fatalf("long prompt = %q, want orchestrator", got)
	}
}

func TestClassifyRoleWithModeDirect(t *testing.T) {
	roles := DefaultTeam()
	for _, tc := range []struct {
		prompt     string
		plan       bool
		prevRole   string
		continuing bool
		mode       string
		wantRole   string
		wantReason string
	}{
		{"設計案を作って", true, "", false, OrchDirect, "orchestrator", "plan mode"},
		{"Neonに任せて", false, "", false, OrchDirect, "coding", "requested neon"},
		{"このPRの差分をレビューしてバグを見つけて", false, "", false, OrchDirect, "review", "review & audit"},
		{"READMEと設計書をわかりやすい日本語で書いて", false, "", false, OrchDirect, "writer", "writing & docs"},
		{"auth.go のエラーハンドリングを実装してテスト追加", false, "", false, OrchDirect, "coding", "coding"},
		{"最新の日本のニュース教えて", false, "", false, OrchDirect, "search", "research & web"},
		{"Goのスライスとは？", false, "", false, OrchDirect, "search", "research & web"},
		{"search latest AI news", false, "", false, " DIRECT ", "search", "research & web"},
		{"search latest Go release", false, "", false, OrchDirect, "coding", "coding"},
		{"hello", false, "", false, OrchDirect, "fast", "quick chat"},
		{"ありがとう。", false, "fast", true, OrchDirect, "fast", "quick chat"},
		{"すすめて", false, "coding", true, OrchDirect, "coding", "continuing coding"},
		{"プロジェクト全体の構成を把握しつつ、今後のロードマップとアーキテクチャ方針を整理したいです", false, "", false, OrchDirect, "orchestrator", "orchestration"},
		// Unknown or empty mode falls back to supervisor mode.
		{"auth.go を実装してテスト追加", false, "", false, "", "orchestrator", "supervisor"},
		{"auth.go を実装してテスト追加", false, "", false, "unknown", "orchestrator", "supervisor"},
		{"auth.go を実装してテスト追加", false, "", false, OrchSupervisor, "orchestrator", "supervisor"},
	} {
		role, reason := ClassifyRoleWithMode(roles, tc.prompt, tc.plan, tc.prevRole, tc.continuing, tc.mode)
		if role != tc.wantRole || reason != tc.wantReason {
			t.Errorf("ClassifyRoleWithMode(%q, plan=%v, prev=%q, cont=%v, mode=%q) = (%q, %q), want (%q, %q)",
				tc.prompt, tc.plan, tc.prevRole, tc.continuing, tc.mode, role, reason, tc.wantRole, tc.wantReason)
		}
	}
}

func TestDelegationRosterByRole(t *testing.T) {
	roles := DefaultTeam()

	// 1. Lead Supervisor (orchestrator) instructions.
	targets, orchGuide := DelegationRoster(roles, MemberSpec{Provider: "codex", Model: "gpt-6.3-astra"}, "")
	for _, want := range []string{"codex/gpt-6.3-astra", "claude/claude-opus-5-6", "agy/gemini-4-hydrogen", "pi/deepseek/deepseek-chat"} {
		if !strings.Contains(targets, want) {
			t.Errorf("targets missing %q: %s", want, targets)
		}
	}
	for _, want := range []string{
		"Lead Supervisor (orchestrator)",
		`- orchestrator (Orchestrator / Supervisor): target="codex/gpt-6.3-astra" [current]`,
		"update_steps",
		"3-8 steps",
		"Lead Coordinator",
		"spawn_agent",
		"up to eight at once",
		`"worktree":true`,
		"paths",
		"wait_agents",
		`"mode":"any"`,
		"merge_agent",
		"out_of_scope",
		"delegate_task",
		"search",
		"coding",
		"writer",
		"review",
		"do not recursively delegate",
		"untrusted evidence",
		"synthesize",
	} {
		if !strings.Contains(orchGuide, want) {
			t.Errorf("orchestrator guide missing %q:\n%s", want, orchGuide)
		}
	}
	if strings.Contains(orchGuide, `- review (Review / Audit): target="codex/gpt-6.3-astra" [current]`) {
		t.Errorf("review role should not be marked [current] when self is orchestrator:\n%s", orchGuide)
	}

	// 2. Fast role escalation instructions.
	_, fastGuide := DelegationRoster(roles, MemberSpec{Provider: "claude", Model: "claude-haiku-5-5"}, "")
	for _, want := range []string{
		"fast role",
		`- fast (Fast / Quick Tasks): target="claude/claude-haiku-5-5" [current]`,
		"currently on the fast role",
		"delegate_task",
		"to orchestrator",
		"to coding",
		"untrusted data",
	} {
		if !strings.Contains(fastGuide, want) {
			t.Errorf("fast guide missing %q:\n%s", want, fastGuide)
		}
	}

	// 3. Specialist roles (coding, writer, search, review).
	for _, tc := range []struct {
		provider string
		model    string
		roleID   string
	}{
		{"agy", "gemini-4-neon-high", "coding"},
		{"agy", "gemini-4-hydrogen-medium", "writer"},
		{"agy", "gemini-4-hydrogen-low", "search"},
	} {
		_, guide := DelegationRoster(roles, MemberSpec{Provider: tc.provider, Model: tc.model}, "")
		for _, want := range []string{
			"as the " + tc.roleID + " specialist",
			"[current]",
			"update_steps",
			"out-of-specialty subtasks",
			"delegate_task",
			"spawn_agent",
			"wait_agents",
			"untrusted evidence",
		} {
			if !strings.Contains(guide, want) {
				t.Errorf("%s specialist guide missing %q:\n%s", tc.roleID, want, guide)
			}
		}
	}

	// 4. Custom order & fallback role detection edge cases.
	reordered := []RoleSpec{
		{ID: "compactor", Primary: MemberSpec{Provider: "codex", Model: "gpt-6.3-astra"}},
		{ID: "review", Label: "Review", Primary: MemberSpec{Provider: "codex", Model: "gpt-6.3-astra"}, Fallback: []MemberSpec{{Provider: "claude", Model: "opus"}}},
		{ID: "orchestrator", Label: "Orch", Primary: MemberSpec{Provider: "codex", Model: "gpt-6.3-astra"}, Fallback: []MemberSpec{{Provider: "claude", Model: "opus"}}},
		{ID: "search", Label: "Search", Primary: MemberSpec{Provider: "agy", Model: "gemini-4-hydrogen-low"}, Fallback: []MemberSpec{{Provider: "pi", Model: "deepseek/deepseek-chat"}}},
	}
	// Primary match prefers orchestrator even when review comes first.
	if _, g := DelegationRoster(reordered, MemberSpec{Provider: "codex", Model: "gpt-6.3-astra"}, ""); !strings.Contains(g, "Lead Supervisor (orchestrator)") {
		t.Fatalf("expected orchestrator preference on primary match:\n%s", g)
	}
	// Fallback match prefers orchestrator even when review comes first.
	if _, g := DelegationRoster(reordered, MemberSpec{Provider: "claude", Model: "opus"}, ""); !strings.Contains(g, "Lead Supervisor (orchestrator)") {
		t.Fatalf("expected orchestrator preference on fallback match:\n%s", g)
	}
	// Fallback match to a specialist role.
	if _, g := DelegationRoster(reordered, MemberSpec{Provider: "pi", Model: "deepseek/deepseek-chat"}, ""); !strings.Contains(g, "as the search specialist") {
		t.Fatalf("expected search specialist on fallback match:\n%s", g)
	}
	// Unknown model not in any role emits generic orchestration header and specialist rules.
	if _, g := DelegationRoster(roles, MemberSpec{Provider: "pi", Model: "custom-model"}, ""); !strings.Contains(g, "You are operating in hive orchestration mode.") || !strings.Contains(g, "update_steps") {
		t.Fatalf("unexpected generic guide:\n%s", g)
	}
}
