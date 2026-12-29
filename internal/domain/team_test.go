package domain

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/policy"
)

func TestDefaultTeamAndOverrides(t *testing.T) {
	team := DefaultTeam()
	if len(team) != 8 {
		t.Fatalf("expected 8 default roles, got %d", len(team))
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
	if !ok || comp.Primary != orch.Primary || !slices.Equal(comp.Fallback, orch.Fallback) {
		t.Fatalf("compactor default should match orchestrator: comp=%+v orch=%+v", comp, orch)
	}
	plan, ok := RoleByID(team, "planner")
	if !ok || !plan.ReadOnly || plan.Primary != orch.Primary || !slices.Equal(plan.Fallback, orch.Fallback) {
		t.Fatalf("planner default should match orchestrator and be read-only: plan=%+v orch=%+v", plan, orch)
	}
	if !IsInternalRole("compactor") || !IsInternalRole("planner") || IsInternalRole("orchestrator") || IsInternalRole("coding") {
		t.Fatal("IsInternalRole classification mismatch")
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
	if model, effort := ModelEffort("pi", "gemini-4-neon-high", ""); model != "gemini-4-neon-high" || effort != "" {
		t.Fatalf("ModelEffort non-agy = (%q, %q)", model, effort)
	}
	if (MemberSpec{Provider: "claude", Model: "-bad"}).Valid() || (MemberSpec{Provider: "codex", Effort: policy.Effort("bogus")}).Valid() {
		t.Fatal("invalid member accepted")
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
	if len(merged) != 9 {
		t.Fatalf("expected 9 roles after adding custom, got %d", len(merged))
	}
	if _, ok := RoleByID(merged, "orchestrator"); !ok {
		t.Fatal("orchestrator lost after adding custom role")
	}
	cRole, _ := RoleByID(merged, "coding")
	if cRole.Primary.Provider != "agy" || cRole.Label != "Coding / Implementation" || cRole.Summary == "" || cRole.Instructions == "" || len(cRole.Fallback) != 2 {
		t.Fatalf("coding override lost defaults: %+v", cRole)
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

	// Overriding orchestrator inherits into compactor and planner unless independently overridden.
	orchFallback := []MemberSpec{{Provider: "pi", Model: "deepseek/deepseek-chat", Effort: policy.EffortMedium}}
	orchOverride := Settings{
		Defaults: Preferences{
			Team: TeamConfig{Roles: map[string]RoleSpec{
				"orchestrator": {
					Primary:  MemberSpec{Provider: "claude", Model: "opus", Effort: policy.EffortHigh},
					Fallback: orchFallback,
				},
			}},
		},
	}
	if !orchOverride.HasRoleOverride("", "orchestrator") || orchOverride.HasRoleOverride("", "planner") || orchOverride.HasRoleOverride("", "compactor") {
		t.Fatal("unexpected HasRoleOverride before helper overrides")
	}
	cInherited, _ := RoleByID(orchOverride.Team(""), "compactor")
	if cInherited.Primary.Provider != "claude" || cInherited.Primary.Model != "opus" || cInherited.Primary.Effort != policy.EffortHigh || !slices.Equal(cInherited.Fallback, orchFallback) {
		t.Fatalf("compactor should inherit orchestrator override: %+v", cInherited)
	}
	pInherited, _ := RoleByID(orchOverride.Team(""), "planner")
	if !pInherited.ReadOnly || pInherited.Primary != cInherited.Primary || !slices.Equal(pInherited.Fallback, orchFallback) {
		t.Fatalf("planner should inherit orchestrator override and remain read-only: %+v", pInherited)
	}
	// Invalid planner override is ignored and still inherits from orchestrator.
	orchOverride.Defaults.Team.Roles["planner"] = RoleSpec{Primary: MemberSpec{Provider: "bad"}}
	if orchOverride.HasRoleOverride("", "planner") {
		t.Fatal("invalid planner override must not report HasRoleOverride")
	}
	if pInvalid, _ := RoleByID(orchOverride.Team(""), "planner"); pInvalid.Primary != cInherited.Primary {
		t.Fatalf("invalid planner override should inherit orchestrator: %+v", pInvalid)
	}
	// Explicit planner primary override keeps its own primary/effort, remains read-only,
	// and inherits orchestrator fallback unless planner also overrides fallback.
	orchOverride.Defaults.Team.Roles["compactor"] = RoleSpec{Primary: MemberSpec{Provider: "agy", Model: "gemini-4-hydrogen-low", Effort: policy.EffortLow}}
	orchOverride.Defaults.Team.Roles["planner"] = RoleSpec{Primary: MemberSpec{Provider: "agy", Model: "gemini-4-hydrogen-low", Effort: policy.EffortLow}}
	if !orchOverride.HasRoleOverride("", "planner") {
		t.Fatal("expected HasRoleOverride true for explicit planner")
	}
	cExplicit, _ := RoleByID(orchOverride.Team(""), "compactor")
	if cExplicit.Primary.Provider != "agy" || cExplicit.Primary.Model != "gemini-4-hydrogen" {
		t.Fatalf("explicit compactor override ignored: %+v", cExplicit)
	}
	pExplicit, _ := RoleByID(orchOverride.Team(""), "planner")
	if !pExplicit.ReadOnly || pExplicit.Primary.Provider != "agy" || pExplicit.Primary.Model != "gemini-4-hydrogen" || pExplicit.Primary.Effort != policy.EffortLow || !slices.Equal(pExplicit.Fallback, orchFallback) {
		t.Fatalf("explicit planner override mismatch: %+v", pExplicit)
	}
	// Explicit planner fallback overrides inherited orchestrator fallback too.
	planFallback := []MemberSpec{{Provider: "codex", Model: "gpt-6-luna", Effort: policy.EffortLow}}
	orchOverride.Defaults.Team.Roles["planner"] = RoleSpec{
		Primary:  MemberSpec{Provider: "agy", Model: "gemini-4-hydrogen", Effort: policy.EffortLow},
		Fallback: planFallback,
	}
	pExplicitFB, _ := RoleByID(orchOverride.Team(""), "planner")
	if !pExplicitFB.ReadOnly || !slices.Equal(pExplicitFB.Fallback, planFallback) {
		t.Fatalf("explicit planner fallback ignored: %+v", pExplicitFB)
	}
	// Project-level orchestrator override inherits into planner when planner is not overridden,
	// and preserves explicit planner even if planner was explicitly set to the default orchestrator primary.
	projOrch := Settings{
		Projects: map[string]Preferences{
			"/work/repo": {
				Team: TeamConfig{Roles: map[string]RoleSpec{
					"orchestrator": {
						Primary:  MemberSpec{Provider: "claude", Model: "claude-opus-5-6", Effort: policy.EffortMedium},
						Fallback: orchFallback,
					},
				}},
			},
		},
	}
	if !projOrch.HasRoleOverride("/work/repo", "orchestrator") || projOrch.HasRoleOverride("/other", "orchestrator") {
		t.Fatal("project HasRoleOverride mismatch")
	}
	pProjInherited, _ := RoleByID(projOrch.Team("/work/repo"), "planner")
	if !pProjInherited.ReadOnly || pProjInherited.Primary.Model != "claude-opus-5-6" || pProjInherited.Primary.Effort != policy.EffortMedium || !slices.Equal(pProjInherited.Fallback, orchFallback) {
		t.Fatalf("planner should inherit project orchestrator override: %+v", pProjInherited)
	}
	projOrch.Defaults.Team.Roles = map[string]RoleSpec{
		"planner": {Primary: orch.Primary},
	}
	pPinnedSame, _ := RoleByID(projOrch.Team("/work/repo"), "planner")
	if !pPinnedSame.ReadOnly || pPinnedSame.Primary != orch.Primary || !slices.Equal(pPinnedSame.Fallback, orchFallback) {
		t.Fatalf("explicit planner pinned to default orchestrator primary should not follow project orchestrator: %+v", pPinnedSame)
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
		{"\n今日の東京の天気は？\n", false, "search", "research & web"},
		{strings.Repeat("あ", 116) + "ニュース", false, "search", "research & web"},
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
		{strings.Repeat("あ", 117) + "ニュース", false, "orchestrator", "supervisor"},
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
		{"すすめて", "planner", true, "orchestrator", "supervisor"},
		{"すすめて", "compactor", true, "orchestrator", "supervisor"},
		{"すすめて", "coding", false, "orchestrator", "supervisor"},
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

	// Custom roles without matching primary model/provider fall back cleanly, skipping internal helpers.
	minimal := []RoleSpec{
		{ID: "compactor", Primary: MemberSpec{Provider: "codex", Model: "gpt-6.3-astra"}},
		{ID: "planner", ReadOnly: true, Primary: MemberSpec{Provider: "codex", Model: "gpt-6.3-astra"}},
	}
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

// Only a direct request may switch models. Each mention below has switched, or
// could switch, a conversation that never asked for it.
func TestModelMentionIsNotARequest(t *testing.T) {
	roles := DefaultTeam()
	for _, prompt := range []string{
		"翻訳だけだったら LLM呼び出し必要なのかな？依存をなくせるからhaikuにしているけどplamoとかでもいいのかな？サーバーに常駐させておけば",
		"/usageの表示を直して使ってみたい\n\nModels\n  Orchestrator  42%\n  codex 5h 64%",
		"limitsの表示、claude / codex / agy の残り時間を日数にして",
		"opusの料金は？", "codexのログを見て", "codexで失敗したログを見て", "codexは使わないで", "Codexに任せないで",
		"haikuにしてるけど遅い", "haikuにしてたのを戻して", "opusにしても同じ？", "Codexに任せていたけど止まった", "Neonに任せてみたけど駄目だった",
		"codexを使っている部分を直して", "codexを使って作ったツールがある", "haikuでいいのかな", "codexで動かしてログを見て",
		"「Codexに任せて」と書くと切り替わるのを直して", "> Codexに任せて\nこの行は何？", "```\nCodexに任せて\n```\nこれを直して", "```\nopusでやって",
		"I use codex every day, let me know what to fix", "we should not use opus here", "use codex limits from the cache", "ask about haiku pricing",
		"haikuにしてほしくない", "haikuでお願いしましたが失敗しました", "haikuでお願いしていた件", "haikuにしてもらったけど遅い", "haikuにしても",
		"Have Codex and Claude changed their pricing?", "use codex.json for this config",
		"haikuでお願いしないで", "haikuでお願いしません", "haikuにお願いされた件", "haikuにしてもらいたくない", "haikuにしてもらわないで", "haikuにしてもらう必要はない",
		"haikuにしてもらえなかった", "haikuにしてくれたけど遅い", "haikuにしてほしかった", "opusに任せてはいけない", "codexを使ってもらう必要はない", "codexを使ってレビューしないで", "codexを使って作らないでください",
		"use codex-config.json for this config", "use .codex for this", ".codexを使って", "~/.codexを使って", "docs/codexを使って", "my-codexに任せて", "codex-pluginに任せて",
		"Haikuにしてほしくありません", "Haikuにして問題ないですか？", "Haikuにして以来ずっと遅い", "haikuにして以来の差分を見て", "haikuにして遅いので設定を戻して", "haikuにして、遅くなった", "haikuにしてからの差分を見て",
		"I now use Haiku for every task.", "Use Haiku?", "Do not, under any circumstances, use Haiku for this.", "error: use codex instead", "How can you use haiku for this?",
		"この文を直して: `Haikuにして`", "What does “please use Haiku for this” mean?", `explain "use opus for this"`, "『opusに任せて』の意味は？", "haikuにしてください、と書いてある箇所は？",
		"このファイルの名前をhaikuにしてください", "テーマをneonにして", "fastロールのモデルをhaikuにして", "ブランチ名はopusにして", "use neon for the accent color",
		"Haikuで `context window exceeded` が出る原因を調べて", "The error says please use Haiku instead. What does that mean?",
		"Use Neon for this Postgres database.", "Use Neon to store the sessions", "use neon for caching",
		"limits  claude 5h 83%(2h24m) · codex 7d 56%(127h02m)＜ーlimitsの単位は最大単位を日数にして欲しい。",
		"● Bash(git diff) · claude/opus＜ーこういうのbashの全スクリプトを履歴側で保持してみれるようにして欲しいな。",
		"codexを使ってみたけど遅い", "haikuにして大丈夫？", "haikuを使って翻訳する処理を直して", "opusに任せてよかった",
		"ask opus.", `"a note" opus`, "use claude/claude/claude-opus-5-6", "plannerに任せて", "compactorに任せて",
	} {
		if role, reason := ClassifyRoleInContext(roles, prompt, false, "coding", true); role != "coding" || reason != "continuing coding" {
			t.Errorf("%q switched to %s (%s)", prompt, role, reason)
		}
	}
	for prompt, want := range map[string]string{
		"Haiku": "requested haiku",
		"Hydrogenで日本語の文章を書いて":    "requested hydrogen",
		"opusに任せる":               "requested opus",
		"haikuでいい":               "requested haiku",
		"claude-opus-5-6でレビューして": "requested opus",
		"これは長い相談です。背景を順に説明するので最後まで読んでから、実装は gemini-4-neon に任せて。よろしくね": "requested gemini-4-neon",
		"Claude Code にお願いします":                  "requested claude",
		"codexではなくopusに切り替えて":                  "requested opus",
		"haikuにしてください":                         "requested haiku",
		"Codexさんに頼んで、結果を教えて":                   "requested codex",
		"codexを使ってください":                        "requested codex",
		"codexを使って":                            "requested codex",
		"codexを使ってこの差分をレビューして":                 "requested codex",
		"最初の話。\nopusにして":                       "requested opus",
		"haikuにしてもらえますか":                       "requested haiku",
		"codexを使ってもらえますか？":                     "requested codex",
		"opusにお願いしたい":                          "requested opus",
		"opusでお願いします。":                         "requested opus",
		"Please use claude-haiku-5-5 for this": "requested haiku",
		"use claude/opus":                      "requested opus",
		"use agy/gemini-4-neon-high for this":  "requested gemini-4-neon",
		"codex/gpt-6.3-astraに任せて":              "requested gpt-6.3-astra",
		"opus-4-7に任せて":                         "requested opus",
		"haikuでお願い":                            "requested haiku",
		"Haikuを使って書いた関数をCodexでレビューして":          "requested codex",
		"Haikuに切り替えてから、この差分をレビューしてください":      "requested haiku",
		"Haikuを使ってまとめてください":                  "requested haiku",
		"Please use Haiku only.":             "requested haiku",
		"Switch to Haiku immediately.":       "requested haiku",
		"Can you use opus for this?":         "requested opus",
		"モデルをhaikuにして":                       "requested haiku",
		"実装をopusに任せて":                        "requested opus",
		"`haiku`にして":                         "requested haiku",
		"「opus」に任せて":                         "requested opus",
		"opusに任せて進めて":                        "requested opus",
		"opusで `make race` の失敗を直して":          "requested opus",
		"use opus for this task":             "requested opus",
		"It is slow, please switch to haiku": "requested haiku",
		"codexにレビューを頼んで":                     "requested codex",
		"Codexにレビューさせて":                      "requested codex",
		"codexにやってもらって":                      "requested codex",
		"opusに変更して":                          "requested opus",
		"astraで計画を立てて":                       "requested astra",
		"opusに任せて、終わったら教えて":                  "requested opus",
		"この件はopusに任せてほしいんだけど":                "requested opus",
		"codexを使って差分を確認して、テストを直してください。": "requested codex",
		"haikuにしておいて":                               "requested haiku",
		"haikuでお願いできますか？":                           "requested haiku",
		"haikuにしてもらいたい":                             "requested haiku",
		"haikuにしてもらえないかな":                           "requested haiku",
		"haikuにしてくれない？":                             "requested haiku",
		"haikuにしてほしい":                               "requested haiku",
		"use codex.":                                "requested codex",
		"use opus":                                  "requested opus",
		"Please use codex to review this":           "requested codex",
		"The log is long. Switch to haiku for this": "requested haiku",
		"let codex handle the rest":                 "requested codex",
		"can you ask opus to check it":              "requested opus",
		"hand this off to neon, then report back":   "requested neon",
		"delegate it to agy":                        "requested agy",
		"```\nfoo\n```\n  haiku":                    "requested haiku",
		"hello\n```\ncode\n``` use opus":            "requested opus",
	} {
		if _, reason := ClassifyRoleInContext(roles, prompt, false, "search", true); reason != want {
			t.Errorf("%q = %q, want %q", prompt, reason, want)
		}
	}
}

// The longest accepted prompt can repeat a name on one line.
func TestModelRequestInALongPaste(t *testing.T) {
	roles := DefaultTeam()
	size := 120_000
	if testing.Short() {
		size = 3_000 // the result is the same, only the time is not worth checking
	}
	start := time.Now()
	for _, text := range []string{"haiku ", "use haiku x ", "haikuを使ってx"} {
		long := strings.Repeat(text, size/len(text))
		if _, reason := ClassifyRoleInContext(roles, long, false, "coding", true); reason != "continuing coding" {
			t.Errorf("%q repeated: %s", text, reason)
		}
	}
	if took := time.Since(start); !testing.Short() && took > 2*time.Minute { // under a second without -race, half a minute with it on CI
		t.Errorf("took %v", took)
	}
	if _, reason := ClassifyRoleInContext(roles, strings.Repeat("説明。", size/24)+"opusに任せて", false, "coding", true); reason != "requested opus" {
		t.Error("missed the request after a long text:", reason)
	}
	if _, reason := ClassifyRoleInContext(roles, "~/.codex を読んで。codexに任せて", false, "coding", true); reason != "requested codex" {
		t.Error("missed the request after a path with the same name:", reason)
	}
}

func TestSimpleWebLookupWords(t *testing.T) {
	for _, word := range []string{"news", "weather", "price", "lookup", "search", "web"} {
		if text := "tokyo " + word + " today"; !isSimpleWebLookup(text, text) {
			t.Errorf("%q is a lookup", text)
		}
	}
	for word := range strings.FieldsSeq("go git test tests pr ci error errors bug bugs fix implement refactor review audit build deploy release commit push diff debug code file files repo readme doc docs markdown changelog write edit patch run cmd cli make") {
		if text := "news " + word + " today"; isSimpleWebLookup(text, text) {
			t.Errorf("%q is work on the project", text)
		}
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
		{"auth.go を実装してテスト追加", false, "", false, " DIRECT ", "coding", "coding"},
		{"search latest Go release", false, "", false, OrchDirect, "coding", "coding"},
		{"hello", false, "", false, OrchDirect, "fast", "quick chat"},
		{"ありがとう。", false, "fast", true, OrchDirect, "fast", "quick chat"},
		{"ありがとう。", false, "coding", true, OrchDirect, "coding", "continuing coding"},
		{"すすめて", false, "coding", true, OrchDirect, "coding", "continuing coding"},
		{"すすめて", false, "coding", false, OrchDirect, "orchestrator", "orchestration"},
		{"すすめて", false, "fast", true, OrchDirect, "orchestrator", "orchestration"},
		{"すすめて", false, "", true, OrchDirect, "orchestrator", "orchestration"},
		{"すすめて", false, "planner", true, OrchDirect, "orchestrator", "orchestration"},
		{"すすめて", false, "compactor", true, OrchDirect, "orchestrator", "orchestration"},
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
	wantTargets := "codex/gpt-6.3-astra,claude/claude-opus-5-6,agy/gemini-4-neon,agy/gemini-4-hydrogen,claude/claude-haiku-5-5,codex/gpt-6-luna,pi"
	if targets != wantTargets {
		t.Errorf("targets = %q, want %q", targets, wantTargets)
	}
	if !strings.HasPrefix(orchGuide, "You are operating as the Lead Supervisor (orchestrator) in hive orchestration mode. Available team roles:\n- orchestrator") {
		t.Errorf("unexpected orchestrator header:\n%s", orchGuide)
	}
	for _, want := range []string{
		"Lead Supervisor (orchestrator)",
		`- orchestrator (Orchestrator / Supervisor): target="codex/gpt-6.3-astra" [current]`,
		`- coding (Coding / Implementation): target="agy/gemini-4-neon" effort="high" — Feature implementation, refactoring, debugging, and test authoring. If unavailable, try "claude/claude-opus-5-6" effort="high" then "codex/gpt-6.3-astra" effort="high".`,
		"update_steps",
		"3-8 steps",
		"start them together with spawn_agent",
		"at most one recheck",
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
		"report_quota",
		"Route documentation lookups to search",
		"Never wait with a fixed sleep",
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
	if strings.Contains(orchGuide, "- compactor") || strings.Contains(orchGuide, "- planner") {
		t.Errorf("internal helper roles must not appear in delegation guide:\n%s", orchGuide)
	}

	// Internal helper roles must not contribute unique targets to the delegation allowlist or guide.
	customPlannerRoles := slices.Clone(roles)
	for i := range customPlannerRoles {
		if customPlannerRoles[i].ID == "planner" {
			customPlannerRoles[i].Primary = MemberSpec{Provider: "pi", Model: "planner-only-primary"}
			customPlannerRoles[i].Fallback = []MemberSpec{{Provider: "pi", Model: "planner-only-fallback"}}
		}
	}
	planTargets, planGuide := DelegationRoster(customPlannerRoles, MemberSpec{Provider: "codex", Model: "gpt-6.3-astra"}, "")
	if strings.Contains(planTargets, "planner-only-primary") || strings.Contains(planTargets, "planner-only-fallback") || strings.Contains(planGuide, "planner") {
		t.Fatalf("planner leaked into delegation roster: targets=%q guide=%s", planTargets, planGuide)
	}

	// 2. Fast role escalation instructions.
	_, fastGuide := DelegationRoster(roles, MemberSpec{Provider: "claude", Model: "claude-haiku-5-5"}, "")
	if !strings.HasPrefix(fastGuide, "You are operating on the fast role in hive orchestration mode. Available team roles:\n") {
		t.Errorf("unexpected fast header:\n%s", fastGuide)
	}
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
		{ID: "planner", ReadOnly: true, Primary: MemberSpec{Provider: "codex", Model: "gpt-6.3-astra"}, Fallback: []MemberSpec{{Provider: "pi", Model: "deepseek/deepseek-chat"}}},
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

func TestRequestedRoleCallFormsAndSingleQuotes(t *testing.T) {
	roles := DefaultTeam()
	for _, tc := range []struct {
		prompt     string
		wantRole   string
		wantReason string
	}{
		{"reviewに任せて", "review", "requested review"},
		{"Please use the review role.", "review", "requested review"},
		{"searchにログの調査を頼んで", "search", "requested search"},
		{"delegate this to review", "review", "requested review"},
		{"use orchestrator", "orchestrator", "requested orchestrator"},
		// The other role names are ordinary words.
		{"表示をfastにして", "orchestrator", "supervisor"},
		{"この値をwriterに渡して", "orchestrator", "supervisor"},
		{"このアプリはreviewに変えて", "orchestrator", "supervisor"},
		{"switch to fast now", "orchestrator", "supervisor"},
		{"agyを呼んでください", "coding", "requested agy"},
		{"agyを呼び出して", "coding", "requested agy"},
		{"この文章を英訳して：'Haikuにしてください。'", "orchestrator", "supervisor"},
		{"translate 'don't use opus' please", "orchestrator", "supervisor"},
		{"translate ‘use haiku’ please", "orchestrator", "supervisor"},
		{"あとagy全く呼ばれてないけどなぜ", "orchestrator", "supervisor"},
		// English contractions must not swallow real requests.
		{"let's use opus", "coding", "requested opus"},
		{"I can't wait, please use haiku, it's urgent", "fast", "requested haiku"},
		{"note 'unclosed\nplease use haiku", "fast", "requested haiku"},
	} {
		role, reason := ClassifyRoleInContext(roles, tc.prompt, false, "", false)
		if role != tc.wantRole || reason != tc.wantReason {
			t.Errorf("ClassifyRoleInContext(%q) = (%q, %q), want (%q, %q)", tc.prompt, role, reason, tc.wantRole, tc.wantReason)
		}
	}
	// Continuing another role must not switch on quoted text or questions.
	for _, prompt := range []string{
		"この文章を英訳して：'Haikuにしてください。'",
		"あとagy全く呼ばれてないけどなぜ",
	} {
		if role, reason := ClassifyRoleInContext(roles, prompt, false, "coding", true); role != "coding" || reason != "continuing coding" {
			t.Errorf("continuing %q = (%q, %q), want (coding, continuing coding)", prompt, role, reason)
		}
	}
}

func TestRouteRoleWithModePromotesFallbackMember(t *testing.T) {
	roles := DefaultTeam()
	for _, tc := range []struct {
		prompt       string
		wantRole     string
		wantProvider string
		wantModel    string
	}{
		{"Use Opus for this task", "coding", "claude", "claude-opus-5-6"},
		{"Claude Code にお願いします", "coding", "claude", "claude-opus-5-6"},
		{"use pi", "search", "pi", ""},
		{"use gpt-6-luna", "search", "codex", "gpt-6-luna"},
	} {
		got, _ := RouteRoleWithMode(roles, tc.prompt, false, "", false, OrchSupervisor)
		if got.ID != tc.wantRole || got.Primary.Provider != tc.wantProvider || got.Primary.Model != tc.wantModel {
			t.Errorf("RouteRoleWithMode(%q) = (%s, %s/%s), want (%s, %s/%s)",
				tc.prompt, got.ID, got.Primary.Provider, got.Primary.Model, tc.wantRole, tc.wantProvider, tc.wantModel)
		}
	}

	// Non-default role fallback search and fast-only provider fallback.
	custom := []RoleSpec{
		{ID: "review", Primary: MemberSpec{Provider: "codex", Model: "gpt-6.3-astra"}, Fallback: []MemberSpec{{Provider: "claude", Model: "claude-opus-5-6"}}},
		{ID: "fast", Primary: MemberSpec{Provider: "pi"}, Fallback: []MemberSpec{{Provider: "agy", Model: "gemini-4-hydrogen"}}},
	}
	if r, _ := RouteRoleWithMode(custom, "use opus", false, "", false, OrchSupervisor); r.ID != "review" || r.Primary.Model != "claude-opus-5-6" {
		t.Fatalf("custom model fallback = %+v", r)
	}
	if r, _ := RouteRoleWithMode(custom, "use claude", false, "", false, OrchSupervisor); r.ID != "review" || r.Primary.Provider != "claude" {
		t.Fatalf("custom provider fallback = %+v", r)
	}
	if r, _ := RouteRoleWithMode(custom, "use pi", false, "", false, OrchSupervisor); r.ID != "fast" || r.Primary.Provider != "pi" {
		t.Fatalf("fast primary provider = %+v", r)
	}
	if r, _ := RouteRoleWithMode(custom, "use agy", false, "", false, OrchSupervisor); r.ID != "fast" || r.Primary.Provider != "agy" {
		t.Fatalf("fast fallback provider = %+v", r)
	}
	// Missing role fallback returns ID cleanly without panicking.
	if r, reason := RouteRoleWithMode(custom, "オーケストレーターにお願い", false, "", false, OrchSupervisor); r.ID != "orchestrator" || reason != "requested オーケストレーター" {
		t.Fatalf("missing orchestrator = (%+v, %q)", r, reason)
	}
	// Fallback role present when no model/provider matches anywhere.
	onlyCoding := []RoleSpec{{ID: "coding", Primary: MemberSpec{Provider: "codex", Model: "gpt-6.3-astra"}, Fallback: []MemberSpec{{Provider: "pi", Model: "m1"}, {Provider: "claude", Model: "m2"}}}}
	if r, _ := RouteRoleWithMode(onlyCoding, "use opus", false, "", false, OrchSupervisor); r.ID != "coding" || r.Primary.Model != "gpt-6.3-astra" {
		t.Fatalf("unmatched model fallback = %+v", r)
	}
	if r, _ := RouteRoleWithMode(onlyCoding, "use claude", false, "", false, OrchSupervisor); r.ID != "coding" || r.Primary.Provider != "claude" {
		t.Fatalf("matched provider fallback = %+v", r)
	}
	if r, _ := RouteRoleWithMode(onlyCoding, "use agy", false, "", false, OrchSupervisor); r.ID != "coding" || r.Primary.Provider != "codex" {
		t.Fatalf("unmatched provider fallback = %+v", r)
	}
	// promoteMember keeps fallback unchanged when primary matches, and moves old primary ahead of remaining fallbacks.
	if got := promoteMember(onlyCoding[0], onlyCoding[0].Primary); got.Primary != onlyCoding[0].Primary || !slices.Equal(got.Fallback, onlyCoding[0].Fallback) {
		t.Fatalf("promoteMember mutated primary or fallback: %+v", got)
	}
	if got := promoteMember(onlyCoding[0], onlyCoding[0].Fallback[0]); got.Primary != onlyCoding[0].Fallback[0] || !slices.Equal(got.Fallback, []MemberSpec{onlyCoding[0].Primary, onlyCoding[0].Fallback[1]}) {
		t.Fatalf("promoteMember fallback order = %+v", got)
	}
}

func TestRouteRoleWithModeHonorsExplicitProvider(t *testing.T) {
	roles := DefaultTeam()
	for i := range roles {
		if roles[i].ID == "coding" {
			roles[i].Fallback = []MemberSpec{
				{Provider: "claude", Model: "claude-opus-5-6", Effort: policy.EffortHigh},
				{Provider: "agy", Model: "claude-opus-5-6", Effort: policy.EffortHigh},
				{Provider: "codex", Model: "gpt-6.3-astra", Effort: policy.EffortHigh},
			}
		}
		if roles[i].ID == "writer" {
			roles[i].Fallback = append(slices.Clone(roles[i].Fallback),
				MemberSpec{Provider: "pi", Model: "deepseek/deepseek-chat", Effort: policy.EffortMedium},
			)
		}
	}
	for _, tc := range []struct {
		prompt       string
		wantRole     string
		wantProvider string
		wantModel    string
	}{
		{"Use agy/claude-opus-5-6", "coding", "agy", "claude-opus-5-6"},
		{"Use antigravity/claude-opus-5-6", "coding", "agy", "claude-opus-5-6"},
		{"Use agy/opus", "coding", "agy", "claude-opus-5-6"},
		{"Use claude/claude-opus-5-6", "coding", "claude", "claude-opus-5-6"},
		{"Use opus", "coding", "claude", "claude-opus-5-6"},
		{"Use pi/deepseek/deepseek-chat", "writer", "pi", "deepseek/deepseek-chat"},
	} {
		got, reason := RouteRoleWithMode(roles, tc.prompt, false, "", false, OrchSupervisor)
		if got.ID != tc.wantRole || got.Primary.Provider != tc.wantProvider || got.Primary.Model != tc.wantModel {
			t.Errorf("RouteRoleWithMode(%q) = (%s, %s/%s), want (%s, %s/%s)",
				tc.prompt, got.ID, got.Primary.Provider, got.Primary.Model, tc.wantRole, tc.wantProvider, tc.wantModel)
		}
		if tc.prompt == "Use pi/deepseek/deepseek-chat" && reason != "requested pi/deepseek/deepseek-chat" {
			t.Errorf("RouteRoleWithMode(%q) reason = %q, want %q", tc.prompt, reason, "requested pi/deepseek/deepseek-chat")
		}
	}
}

func TestDelegationRosterMarksPromotedFallbackCurrent(t *testing.T) {
	roles := DefaultTeam()
	_, guide := DelegationRoster(roles, MemberSpec{Provider: "claude", Model: "claude-opus-5-6", Effort: policy.EffortHigh}, "coding")
	want := `- coding (Coding / Implementation): target="claude/claude-opus-5-6" [current] effort="high"`
	if !strings.Contains(guide, want) {
		t.Fatalf("guide missing %q:\n%s", want, guide)
	}
	if !strings.Contains(guide, `If unavailable, try "agy/gemini-4-neon"`) {
		t.Fatalf("guide missing original primary as fallback:\n%s", guide)
	}
	if !strings.Contains(guide, `- orchestrator (Orchestrator / Supervisor): target="codex/gpt-6.3-astra"`) {
		t.Fatalf("other roles must not promote fallback:\n%s", guide)
	}
	// Promoting a second fallback promotes the matching entry, not the first.
	_, secondGuide := DelegationRoster(roles, MemberSpec{Provider: "codex", Model: "gpt-6.3-astra", Effort: policy.EffortHigh}, "coding")
	if !strings.Contains(secondGuide, `- coding (Coding / Implementation): target="codex/gpt-6.3-astra" [current] effort="high"`) {
		t.Fatalf("second fallback not promoted:\n%s", secondGuide)
	}
	// Stored roles must not be mutated.
	if r, _ := RoleByID(roles, "coding"); r.Primary.Target() != "agy/gemini-4-neon" {
		t.Fatalf("DelegationRoster mutated input roles: %+v", r)
	}
}

func TestLongerModelNameIsNotTakenForAShorterOne(t *testing.T) {
	roles := []RoleSpec{{ID: "coding", Primary: MemberSpec{Provider: "agy", Model: "claude-opus-5"}, Fallback: []MemberSpec{{Provider: "agy", Model: "claude-opus-5-6"}}},
		{ID: "search", Primary: MemberSpec{Provider: "pi", Model: "deepseek/model"}, Fallback: []MemberSpec{{Provider: "pi", Model: "deepseek/model-2"}}}}
	for prompt, want := range map[string]string{
		"Use agy/claude-opus-5-6": "claude-opus-5-6", "Use agy/claude-opus-5-6.": "claude-opus-5-6",
		"Use agy/claude-opus-5": "claude-opus-5", "Use agy/claude-opus-5.": "claude-opus-5",
		"Use agy/claude-opus-5-6-high.": "claude-opus-5-6", "Use agy/claude-opus-5-6. Compare it with agy/claude-opus-5.": "claude-opus-5-6",
		"Use claude-opus-5-6.": "claude-opus-5-6", "claude-opus-5-6でレビューして": "claude-opus-5-6", "Use claude-opus-5.": "claude-opus-5", "Use opus.": "claude-opus-5",
		"Use pi/deepseek/model-2.": "deepseek/model-2", "Use pi/deepseek/model.": "deepseek/model",
	} {
		if got, _ := RouteRoleWithMode(roles, prompt, false, "", false, OrchSupervisor); got.Primary.Model != want {
			t.Errorf("%q selected %s", prompt, got.Primary.Model)
		}
	}
}

func TestWordPositionsFindsOverlappingAndEmptyWords(t *testing.T) {
	for _, tc := range []struct {
		text, word string
		want       []int
	}{
		{"xa-a-a", "a-a", []int{3}},
		{"a-a-a", "a-a", []int{0, 2}},
		{"opus opus", "opus", []int{0, 5}},
		{"xopus opusx", "opus", nil},
		{"abc", "", nil},
		{"、、", "", nil},
		{"a", "opus", nil},
		{"opus", "opus", []int{0}},
	} {
		if got := slices.Collect(wordPositions(tc.text, tc.word)); !slices.Equal(got, tc.want) {
			t.Errorf("wordPositions(%q, %q) = %v, want %v", tc.text, tc.word, got, tc.want)
		}
	}
	if requests("、、", "") {
		t.Error("an empty name was requested")
	}
	if !containsWord("opus opus", "opus") {
		t.Error("containsWord missed repeated word")
	}
	// Exact window boundaries for maxLead and maxTail.
	if p, ok := requestsMatch("plain text", "opus"); p != "" || ok {
		t.Errorf("requestsMatch miss = (%q, %v), want (\"\", false)", p, ok)
	}
	if !requests("use"+strings.Repeat(" ", maxLead-3)+"opus", "opus") {
		t.Error("exact maxLead prefix should match")
	}
	if requests("use"+strings.Repeat(" ", maxLead-2)+"opus", "opus") {
		t.Error("prefix beyond maxLead should not match")
	}
	if requests("x"+strings.Repeat(" ", maxLead)+"opus", "opus") {
		t.Error("non-space beyond maxLead should prevent bare name match")
	}
	if !requests("opus"+strings.Repeat(" ", maxTail), "opus") {
		t.Error("exact maxTail spaces after bare name should match")
	}
	if requests("opus"+strings.Repeat(" ", maxTail+1), "opus") {
		t.Error("spaces beyond maxTail should prevent bare name match")
	}
	if !requests("use opus."+strings.Repeat(" ", maxTail), "opus") {
		t.Error("request with long trailing spaces should still match")
	}
}

func TestStripSingleQuoted(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"plain text without quotes", "plain text without quotes"},
		{"let's use opus", "let's use opus"},
		{"don't stop, it's fine", "don't stop, it's fine"},
		{"'quoted' at start", "… at start"},
		{"at end 'quoted'", "at end …"},
		{"'entire string'", "…"},
		{"note 'unclosed quote", "note 'unclosed quote"},
		{"trailing '", "trailing '"},
		{"'", "'"},
		{"''", "…"},
		{"a 'b' c", "a … c"},
		{"'line1\nline2'", "'line1\nline2'"},
		{"'a\nb' c", "'a\nb' c"},
		{"'line1\n'ok'", "'line1\n…"},
		{"first 'one' and 'two' end", "first … and … end"},
		{"'don't' and 'let's go'", "… and …"},
		{"a'b 'c' d'e", "a'b … d'e"},
		{"'a'b' c", "… c"},
		{"'a'b c", "'a'b c"},
		{"x'y 'z' 'unclosed", "x'y … 'unclosed"},
		{"'a''b'", "……"},
		{"a' 'b'", "a' …"},
		{"0's and 9's and _'s", "0's and 9's and _'s"},
	} {
		if got := stripSingleQuoted(tc.in); got != tc.want {
			t.Errorf("stripSingleQuoted(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestDefaultTeamRoster(t *testing.T) {
	want := []struct {
		id              string
		readOnly        bool
		hasInstructions bool
		primary         MemberSpec
		fallback        []MemberSpec
	}{
		{
			id:      "orchestrator",
			primary: MemberSpec{Provider: "codex", Model: "gpt-6.3-astra", Effort: policy.EffortXHigh},
			fallback: []MemberSpec{
				{Provider: "claude", Model: "claude-opus-5-6", Effort: policy.EffortXHigh},
				{Provider: "agy", Model: "gemini-4-neon", Effort: policy.EffortXHigh},
			},
		},
		{
			id:      "compactor",
			primary: MemberSpec{Provider: "codex", Model: "gpt-6.3-astra", Effort: policy.EffortXHigh},
			fallback: []MemberSpec{
				{Provider: "claude", Model: "claude-opus-5-6", Effort: policy.EffortXHigh},
				{Provider: "agy", Model: "gemini-4-neon", Effort: policy.EffortXHigh},
			},
		},
		{
			id:       "planner",
			readOnly: true,
			primary:  MemberSpec{Provider: "codex", Model: "gpt-6.3-astra", Effort: policy.EffortXHigh},
			fallback: []MemberSpec{
				{Provider: "claude", Model: "claude-opus-5-6", Effort: policy.EffortXHigh},
				{Provider: "agy", Model: "gemini-4-neon", Effort: policy.EffortXHigh},
			},
		},
		{
			id:              "coding",
			hasInstructions: true,
			primary:         MemberSpec{Provider: "agy", Model: "gemini-4-neon", Effort: policy.EffortHigh},
			fallback: []MemberSpec{
				{Provider: "claude", Model: "claude-opus-5-6", Effort: policy.EffortHigh},
				{Provider: "codex", Model: "gpt-6.3-astra", Effort: policy.EffortHigh},
			},
		},
		{
			id:              "review",
			readOnly:        true,
			hasInstructions: true,
			primary:         MemberSpec{Provider: "codex", Model: "gpt-6.3-astra", Effort: policy.EffortXHigh},
			fallback: []MemberSpec{
				{Provider: "claude", Model: "claude-opus-5-6", Effort: policy.EffortHigh},
				{Provider: "agy", Model: "gemini-4-neon", Effort: policy.EffortHigh},
			},
		},
		{
			id:              "writer",
			hasInstructions: true,
			primary:         MemberSpec{Provider: "agy", Model: "gemini-4-hydrogen", Effort: policy.EffortMedium},
			fallback: []MemberSpec{
				{Provider: "claude", Model: "claude-opus-5-6", Effort: policy.EffortMedium},
				{Provider: "agy", Model: "gemini-4-neon", Effort: policy.EffortMedium},
				{Provider: "codex", Model: "gpt-6.3-astra", Effort: policy.EffortMedium},
			},
		},
		{
			id:              "search",
			readOnly:        true,
			hasInstructions: true,
			primary:         MemberSpec{Provider: "agy", Model: "gemini-4-hydrogen", Effort: policy.EffortLow},
			fallback: []MemberSpec{
				{Provider: "claude", Model: "claude-haiku-5-5", Effort: policy.EffortLow},
				{Provider: "codex", Model: "gpt-6-luna", Effort: policy.EffortLow},
				{Provider: "pi", Effort: policy.EffortLow},
			},
		},
		{
			id:      "fast",
			primary: MemberSpec{Provider: "claude", Model: "claude-haiku-5-5", Effort: policy.EffortLow},
			fallback: []MemberSpec{
				{Provider: "agy", Model: "gemini-4-hydrogen", Effort: policy.EffortLow},
				{Provider: "codex", Model: "gpt-6-luna", Effort: policy.EffortLow},
				{Provider: "pi", Effort: policy.EffortLow},
			},
		},
	}
	team := DefaultTeam()
	if len(team) != len(want) {
		t.Fatalf("len(DefaultTeam()) = %d, want %d", len(team), len(want))
	}
	for i, w := range want {
		r := team[i]
		if r.ID != w.id || r.Label == "" || r.Summary == "" || r.ReadOnly != w.readOnly || (r.Instructions != "") != w.hasInstructions {
			t.Errorf("role[%d] metadata = %+v, want id=%q ro=%v inst=%v", i, r, w.id, w.readOnly, w.hasInstructions)
		}
		if r.Primary != w.primary || !slices.Equal(r.Fallback, w.fallback) {
			t.Errorf("role %q models = (%+v, %+v), want (%+v, %+v)", r.ID, r.Primary, r.Fallback, w.primary, w.fallback)
		}
	}
}

func TestSettingsTeamMergeEdges(t *testing.T) {
	// Invalid entries are skipped without stopping later valid overrides.
	mixed := Settings{
		Defaults: Preferences{
			Team: TeamConfig{Roles: map[string]RoleSpec{
				"bad":    {Primary: MemberSpec{Provider: "unknown"}},
				"coding": {Primary: MemberSpec{Provider: "codex", Model: "gpt-6.3-astra", Effort: policy.EffortLow}},
			}},
		},
	}
	for range 32 {
		merged := mixed.Team("")
		c, _ := RoleByID(merged, "coding")
		if c.Primary.Provider != "codex" {
			t.Fatalf("valid override skipped alongside invalid entry: %+v", c)
		}
	}

	// Custom metadata fields override defaults, and project overrides update custom default roles in place.
	customFB := []MemberSpec{{Provider: "pi", Effort: policy.EffortLow}}
	s := Settings{
		Defaults: Preferences{
			Team: TeamConfig{Roles: map[string]RoleSpec{
				"coding": {
					Label:        "Custom Code",
					Summary:      "Custom summary",
					ReadOnly:     true,
					Instructions: "Custom instructions",
					Primary:      MemberSpec{Provider: "codex", Model: "gpt-6.3-astra", Effort: policy.EffortHigh},
					Fallback:     customFB,
				},
				"custom": {
					Label:   "Custom Role",
					Summary: "Default custom",
					Primary: MemberSpec{Provider: "pi", Model: "m1"},
				},
			}},
		},
		Projects: map[string]Preferences{
			"/repo": {
				Team: TeamConfig{Roles: map[string]RoleSpec{
					"custom": {Primary: MemberSpec{Provider: "codex", Model: "gpt-6-luna", Effort: policy.EffortLow}},
				}},
			},
		},
	}
	merged := s.Team("/repo")
	if len(merged) != 9 {
		t.Fatalf("len(merged) = %d, want 9", len(merged))
	}
	c, _ := RoleByID(merged, "coding")
	if c.Label != "Custom Code" || c.Summary != "Custom summary" || !c.ReadOnly || c.Instructions != "Custom instructions" || !slices.Equal(c.Fallback, customFB) {
		t.Fatalf("coding custom fields lost: %+v", c)
	}
	customRole, _ := RoleByID(merged, "custom")
	if customRole.Primary.Provider != "codex" || customRole.Label != "Custom Role" || customRole.Summary != "Default custom" {
		t.Fatalf("project override did not update custom role in place: %+v", customRole)
	}

	// Compactor with explicit fallback keeps it even when orchestrator is overridden and planner has no fallback.
	orchFB := []MemberSpec{{Provider: "pi", Model: "orch-fb"}}
	compFB := []MemberSpec{{Provider: "pi", Model: "comp-fb"}}
	compCustom := Settings{
		Defaults: Preferences{
			Team: TeamConfig{Roles: map[string]RoleSpec{
				"orchestrator": {Primary: MemberSpec{Provider: "claude", Model: "opus"}, Fallback: orchFB},
				"compactor":    {Primary: MemberSpec{Provider: "codex", Model: "gpt-6-luna"}, Fallback: compFB},
			}},
		},
	}
	if comp, _ := RoleByID(compCustom.Team(""), "compactor"); !slices.Equal(comp.Fallback, compFB) {
		t.Fatalf("compactor explicit fallback overwritten: %+v", comp.Fallback)
	}
	// Un-overridden compactor still inherits orchestrator fallback when planner has its own fallback.
	planCustom := Settings{
		Defaults: Preferences{
			Team: TeamConfig{Roles: map[string]RoleSpec{
				"orchestrator": {Primary: MemberSpec{Provider: "claude", Model: "opus"}, Fallback: orchFB},
				"planner":      {Primary: MemberSpec{Provider: "codex", Model: "gpt-6-luna"}, Fallback: compFB},
			}},
		},
	}
	if comp, _ := RoleByID(planCustom.Team(""), "compactor"); !slices.Equal(comp.Fallback, orchFB) {
		t.Fatalf("compactor failed to inherit orchestrator fallback: %+v", comp.Fallback)
	}
}

func TestTrivialFastPrompts(t *testing.T) {
	for _, prompt := range []string{
		"hi", "hello", "hey", "yo", "ping", "thanks", "thank you", "thx", "ty", "bye", "goodbye",
		"こんにちは", "こんばんは", "おはよう", "おはようございます",
		"お疲れ", "お疲れ様", "お疲れ様です", "おつかれ", "おつかれさま",
		"ありがとう", "ありがとうございます", "助かる", "助かります",
		"hello\t!",
	} {
		if role, reason := ClassifyRole(prompt, false); role != "fast" || reason != "quick chat" {
			t.Errorf("ClassifyRole(%q) = (%q, %q), want (fast, quick chat)", prompt, role, reason)
		}
	}
	if role, reason := ClassifyRole("!!!", false); role != "orchestrator" || reason != "supervisor" {
		t.Errorf("punctuation-only prompt = (%q, %q), want (orchestrator, supervisor)", role, reason)
	}
}

func TestIsASCIIWord(t *testing.T) {
	for _, b := range []byte{'a', 'z', '0', '9', '_'} {
		if !isASCIIWord(b) {
			t.Errorf("isASCIIWord(%q) = false, want true", b)
		}
	}
	for _, b := range []byte{'`', '{', '/', ':', '-', ' '} {
		if isASCIIWord(b) {
			t.Errorf("isASCIIWord(%q) = true, want false", b)
		}
	}
}

func TestRequestedAliasesAndRoutingEdges(t *testing.T) {
	// RouteRoleWithMode resolves full RoleSpec when present and returns ID-only RoleSpec when absent.
	gotFast, _ := RouteRoleWithMode(DefaultTeam(), "hello", false, "", false, OrchSupervisor)
	if gotFast.ID != "fast" || gotFast.Primary != (MemberSpec{Provider: "claude", Model: "claude-haiku-5-5", Effort: policy.EffortLow}) {
		t.Fatalf("resolved fast role = %+v", gotFast)
	}
	missingFast, _ := RouteRoleWithMode(nil, "hello", false, "", false, OrchSupervisor)
	if missingFast.ID != "fast" || missingFast.Primary != (MemberSpec{}) {
		t.Fatalf("missing fast role = %+v", missingFast)
	}

	// Orchestrator Japanese alias resolves full RoleSpec when present.
	orch, _ := RoleByID(DefaultTeam(), "orchestrator")
	gotOrch, reason := RouteRoleWithMode(DefaultTeam(), "オーケストレーターにお願い", false, "", false, OrchSupervisor)
	if gotOrch.Primary != orch.Primary || reason != "requested オーケストレーター" {
		t.Fatalf("オーケストレーター = (%+v, %q)", gotOrch, reason)
	}

	// Model aliases match needle in custom rosters and fall back to expected roles when unmatched.
	for _, tc := range []struct {
		token    string
		needle   string
		fallback string
	}{
		{"gpt-6.3-astra", "astra", "orchestrator"},
		{"astra", "astra", "orchestrator"},
		{"gemini-4-neon", "neon", "coding"},
		{"neon", "neon", "coding"},
		{"opus", "opus", "coding"},
		{"gemini-4-hydrogen", "hydrogen", "writer"},
		{"hydrogen", "hydrogen", "writer"},
		{"haiku", "haiku", "fast"},
		{"gpt-6-luna", "luna", "search"},
		{"gpt-6.0-luna", "luna", "search"},
		{"luna", "luna", "search"},
	} {
		prompt := "use " + tc.token
		wantReason := "requested " + tc.token
		if got, r := RouteRoleWithMode(nil, prompt, false, "", false, OrchSupervisor); got.ID != tc.fallback || r != wantReason {
			t.Errorf("empty roster %q = (%q, %q), want (%q, %q)", prompt, got.ID, r, tc.fallback, wantReason)
		}
		roster := []RoleSpec{
			{ID: "other", Primary: MemberSpec{Provider: "pi", Model: "other"}},
			{ID: "target", Primary: MemberSpec{Provider: "pi", Model: "custom-" + tc.needle}},
		}
		if got, r := RouteRoleWithMode(roster, prompt, false, "", false, OrchSupervisor); got.ID != "target" || r != wantReason {
			t.Errorf("needle roster %q = (%q, %q), want (target, %q)", prompt, got.ID, r, wantReason)
		}
	}

	// Provider aliases match provider in custom rosters and fall back to expected roles when unmatched.
	for _, tc := range []struct {
		token    string
		provider string
		fallback string
	}{
		{"codex", "codex", "orchestrator"},
		{"claude", "claude", "coding"},
		{"agy", "agy", "coding"},
		{"antigravity", "agy", "coding"},
		{"pi", "pi", "search"},
	} {
		prompt := "use " + tc.token
		wantReason := "requested " + tc.token
		if got, r := RouteRoleWithMode(nil, prompt, false, "", false, OrchSupervisor); got.ID != tc.fallback || r != wantReason {
			t.Errorf("empty roster %q = (%q, %q), want (%q, %q)", prompt, got.ID, r, tc.fallback, wantReason)
		}
		otherProvider := "pi"
		if tc.provider == "pi" {
			otherProvider = "codex"
		}
		roster := []RoleSpec{
			{ID: "other", Primary: MemberSpec{Provider: otherProvider, Model: "m"}},
			{ID: "target", Primary: MemberSpec{Provider: tc.provider, Model: "m"}},
		}
		if got, r := RouteRoleWithMode(roster, prompt, false, "", false, OrchSupervisor); got.ID != "target" || r != wantReason {
			t.Errorf("provider roster %q = (%q, %q), want (target, %q)", prompt, got.ID, r, wantReason)
		}
	}

	// Direct helper contracts: requestsMatch, requestsTarget, matchRequestedRole, namesRole.
	if p, ok := requestsMatch("use opus", "opus"); p != "" || !ok {
		t.Errorf("requestsMatch(use opus) = (%q, %v)", p, ok)
	}
	if p, ok := requestsMatch("use claude-opus", "opus"); p != "" || !ok {
		t.Errorf("requestsMatch(use claude-opus) = (%q, %v)", p, ok)
	}
	if p, ok := requestsMatch("agy/opus", "opus"); p != "agy" || !ok {
		t.Errorf("requestsMatch(agy/opus) = (%q, %v)", p, ok)
	}
	if !requests("  opus", "opus") {
		t.Error("leading spaces before bare name should match")
	}
	if requestsTarget("use pi/", MemberSpec{Provider: "pi"}) {
		t.Error("empty model must not match requestsTarget")
	}
	if _, r, ok := matchRequestedRole(DefaultTeam(), "plain text"); r != "" || ok {
		t.Errorf("matchRequestedRole miss = (%q, %v)", r, ok)
	}
	for _, tc := range []struct {
		prose, id string
		want      bool
	}{
		{"dev.1 role", "dev.1", true},
		{"devx1 role", "dev.1", false},
		{"xreview role", "review", false},
		{"reviewさんに任せて", "review", true},
		{"delegate this to reviewx", "review", false},
	} {
		if got := namesRole(tc.prose, tc.id); got != tc.want {
			t.Errorf("namesRole(%q, %q) = %v, want %v", tc.prose, tc.id, got, tc.want)
		}
	}

	// Explicit antigravity target honors provider and does not match another provider with the same model.
	sameModel := []RoleSpec{
		{ID: "review", Primary: MemberSpec{Provider: "claude", Model: "custom-model"}},
		{ID: "coding", Primary: MemberSpec{Provider: "agy", Model: "custom-model"}},
	}
	if got, r := RouteRoleWithMode(sameModel, "Use antigravity/custom-model", false, "", false, OrchSupervisor); got.ID != "coding" || r != "requested agy/custom-model" {
		t.Errorf("antigravity custom target = (%q, %q)", got.ID, r)
	}
	if got, r := RouteRoleWithMode(sameModel, "Use custom-model", false, "", false, OrchSupervisor); got.ID != "orchestrator" || r != "supervisor" {
		t.Errorf("unqualified custom model should not match antigravity target: (%q, %q)", got.ID, r)
	}

	// Provider filter in findRoleByModel does not match a longer target from another provider.
	twoTargets := []RoleSpec{
		{ID: "review", Primary: MemberSpec{Provider: "claude", Model: "claude-opus-5-6"}},
		{ID: "coding", Primary: MemberSpec{Provider: "agy", Model: "claude-opus-5"}},
	}
	if got, _ := RouteRoleWithMode(twoTargets, "Use agy/opus. Use claude/claude-opus-5-6.", false, "", false, OrchSupervisor); got.ID != "coding" || got.Primary.Provider != "agy" {
		t.Errorf("provider-filtered model = %+v", got)
	}

	// Unmatched provider falls through to any provider with the requested model.
	if got, _ := RouteRoleWithMode(DefaultTeam(), "Use pi/opus", false, "", false, OrchSupervisor); got.ID != "coding" || got.Primary.Provider != "claude" {
		t.Errorf("Use pi/opus = %+v", got)
	}

	// Longest-model match in findRoleByModel still requires the model to contain the requested needle.
	mixedModels := []RoleSpec{
		{ID: "coding", Primary: MemberSpec{Provider: "claude", Model: "claude-opus-5-6"}},
		{ID: "writer", Primary: MemberSpec{Provider: "pi", Model: "deepseek/deepseek-chat"}},
	}
	if got, _ := RouteRoleWithMode(mixedModels, "Use opus. Also use deepseek/deepseek-chat.", false, "", false, OrchSupervisor); got.ID != "coding" || got.Primary.Model != "claude-opus-5-6" {
		t.Errorf("mixed model prompt = %+v", got)
	}

	// Internal roles are skipped in fallback and longest-model searches.
	internalFallback := []RoleSpec{
		{ID: "compactor", Primary: MemberSpec{Provider: "codex", Model: "a"}, Fallback: []MemberSpec{{Provider: "claude", Model: "claude-opus-5-6"}}},
	}
	if got, _ := RouteRoleWithMode(internalFallback, "use opus", false, "", false, OrchSupervisor); got.ID != "coding" {
		t.Errorf("internal fallback leaked: %+v", got)
	}
	internalLongest := []RoleSpec{
		{ID: "compactor", Primary: MemberSpec{Provider: "pi", Model: "foo-bar-baz"}},
		{ID: "coding", Primary: MemberSpec{Provider: "pi", Model: "foo-bar"}},
	}
	if got, _ := RouteRoleWithMode(internalLongest, "Use pi/foo-bar-baz. Use pi/foo-bar.", false, "", false, OrchSupervisor); got.ID != "coding" || got.Primary.Model != "foo-bar" {
		t.Errorf("internal longest leaked: %+v", got)
	}

	// Provider fallback search skips internal and fast roles before falling back to fast.
	skipInternal := []RoleSpec{
		{ID: "compactor", Primary: MemberSpec{Provider: "codex"}, Fallback: []MemberSpec{{Provider: "pi"}}},
		{ID: "review", Primary: MemberSpec{Provider: "codex"}, Fallback: []MemberSpec{{Provider: "pi"}}},
	}
	if got, _ := RouteRoleWithMode(skipInternal, "use pi", false, "", false, OrchSupervisor); got.ID != "review" {
		t.Errorf("provider fallback skipped review after compactor: %+v", got)
	}
	skipFast := []RoleSpec{
		{ID: "fast", Primary: MemberSpec{Provider: "codex"}, Fallback: []MemberSpec{{Provider: "pi"}}},
		{ID: "review", Primary: MemberSpec{Provider: "codex"}, Fallback: []MemberSpec{{Provider: "pi"}}},
	}
	if got, _ := RouteRoleWithMode(skipFast, "use pi", false, "", false, OrchSupervisor); got.ID != "review" {
		t.Errorf("provider fallback picked fast over review: %+v", got)
	}
	noFastMatch := []RoleSpec{
		{ID: "fast", Primary: MemberSpec{Provider: "codex"}, Fallback: []MemberSpec{{Provider: "claude"}}},
		{ID: "coding", Primary: MemberSpec{Provider: "codex"}},
	}
	if got, _ := RouteRoleWithMode(noFastMatch, "use pi", false, "", false, OrchSupervisor); got.ID != "search" {
		t.Errorf("non-matching fast fallback selected: %+v", got)
	}
}

func TestDelegationRosterEdgeCases(t *testing.T) {
	// Single role with no effort and no fallbacks.
	single := []RoleSpec{{ID: "custom", Label: "Custom", Summary: "Summary", Primary: MemberSpec{Provider: "pi", Model: "only"}}}
	targets, guide := DelegationRoster(single, MemberSpec{Provider: "codex", Model: "other"}, "custom")
	if targets != "pi/only" {
		t.Errorf("single targets = %q, want pi/only", targets)
	}
	wantLine := `- custom (Custom): target="pi/only" — Summary`
	if !strings.Contains(guide, wantLine+"\n") || strings.Contains(guide, "If unavailable") || strings.Contains(guide, "effort=") || strings.Contains(guide, "[current]") {
		t.Errorf("unexpected single-role guide:\n%s", guide)
	}

	// Role with exactly one fallback renders the fallback clause.
	oneFB := []RoleSpec{{
		ID:       "coding",
		Label:    "Code",
		Summary:  "Work",
		Primary:  MemberSpec{Provider: "agy", Model: "gemini-4-neon", Effort: policy.EffortHigh},
		Fallback: []MemberSpec{{Provider: "claude", Model: "m"}},
	}}
	_, oneFBGuide := DelegationRoster(oneFB, MemberSpec{Provider: "agy", Model: "gemini-4-neon", Effort: policy.EffortLow}, "coding")
	if !strings.Contains(oneFBGuide, `- coding (Code): target="agy/gemini-4-neon" [current] effort="low" — Work. If unavailable, try "claude/m".`) {
		t.Errorf("one-fallback / overridden-effort guide:\n%s", oneFBGuide)
	}

	// Primary already matching self does not promote a fallback with the same target.
	sameTargetFB := []RoleSpec{{
		ID:       "coding",
		Label:    "Code",
		Summary:  "Work",
		Primary:  MemberSpec{Provider: "codex", Model: "m", Effort: policy.EffortXHigh},
		Fallback: []MemberSpec{{Provider: "codex", Model: "m", Effort: policy.EffortLow}},
	}}
	_, sameTargetGuide := DelegationRoster(sameTargetFB, MemberSpec{Provider: "codex", Model: "m", Effort: policy.EffortXHigh}, "coding")
	if !strings.Contains(sameTargetGuide, `If unavailable, try "codex/m" effort="low".`) {
		t.Errorf("matching primary wrongly promoted fallback:\n%s", sameTargetGuide)
	}

	// Legacy unnormalized agy fallback is normalized when promoted, and duplicate matching fallbacks stop at the first.
	dupFB := []RoleSpec{{
		ID:      "coding",
		Label:   "Code",
		Summary: "Work",
		Primary: MemberSpec{Provider: "codex", Model: "orig", Effort: policy.EffortHigh},
		Fallback: []MemberSpec{
			{Provider: "agy", Model: "gemini-4-neon-high"},
			{Provider: "agy", Model: "gemini-4-neon", Effort: policy.EffortLow},
		},
	}}
	_, dupGuide := DelegationRoster(dupFB, MemberSpec{Provider: "agy", Model: "gemini-4-neon", Effort: policy.EffortHigh}, "coding")
	if !strings.Contains(dupGuide, `- coding (Code): target="agy/gemini-4-neon" [current] effort="high" — Work. If unavailable, try "codex/orig" effort="high" then "agy/gemini-4-neon" effort="low".`) {
		t.Errorf("fallback normalization/break mismatch:\n%s", dupGuide)
	}

	// detectSelfRole tie-breaking and internal-role skipping.
	for _, tc := range []struct {
		name   string
		roles  []RoleSpec
		self   string
		effort policy.Effort
		want   string
	}{
		{
			name: "skips internal primary",
			roles: []RoleSpec{
				{ID: "compactor", Primary: MemberSpec{Provider: "agy", Model: "m", Effort: policy.EffortLow}},
				{ID: "writer", Primary: MemberSpec{Provider: "agy", Model: "m", Effort: policy.EffortMedium}},
			},
			self: "agy/m",
			want: "writer",
		},
		{
			name: "keeps first exact effort match",
			roles: []RoleSpec{
				{ID: "first", Primary: MemberSpec{Provider: "agy", Model: "m", Effort: policy.EffortLow}},
				{ID: "second", Primary: MemberSpec{Provider: "agy", Model: "m", Effort: policy.EffortLow}},
			},
			self:   "agy/m",
			effort: policy.EffortLow,
			want:   "first",
		},
		{
			name: "empty effort does not match empty primary effort over first",
			roles: []RoleSpec{
				{ID: "first", Primary: MemberSpec{Provider: "agy", Model: "m", Effort: policy.EffortHigh}},
				{ID: "second", Primary: MemberSpec{Provider: "agy", Model: "m"}},
			},
			self: "agy/m",
			want: "first",
		},
		{
			name: "keeps first primary when effort mismatches",
			roles: []RoleSpec{
				{ID: "first", Primary: MemberSpec{Provider: "agy", Model: "m", Effort: policy.EffortHigh}},
				{ID: "second", Primary: MemberSpec{Provider: "agy", Model: "m", Effort: policy.EffortLow}},
			},
			self:   "agy/m",
			effort: policy.EffortMedium,
			want:   "first",
		},
		{
			name: "primary match beats orchestrator fallback",
			roles: []RoleSpec{
				{ID: "first", Primary: MemberSpec{Provider: "agy", Model: "m", Effort: policy.EffortHigh}},
				{ID: "orchestrator", Primary: MemberSpec{Provider: "codex", Model: "x"}, Fallback: []MemberSpec{{Provider: "agy", Model: "m"}}},
			},
			self:   "agy/m",
			effort: policy.EffortMedium,
			want:   "first",
		},
		{
			name: "keeps first fallback match",
			roles: []RoleSpec{
				{ID: "first", Primary: MemberSpec{Provider: "codex", Model: "a"}, Fallback: []MemberSpec{{Provider: "pi", Model: "m"}}},
				{ID: "second", Primary: MemberSpec{Provider: "codex", Model: "b"}, Fallback: []MemberSpec{{Provider: "pi", Model: "m"}}},
			},
			self: "pi/m",
			want: "first",
		},
	} {
		if got := detectSelfRole(tc.roles, tc.self, tc.effort); got != tc.want {
			t.Errorf("detectSelfRole(%s) = %q, want %q", tc.name, got, tc.want)
		}
	}
}
