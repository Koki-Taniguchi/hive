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
		{"すすめて", "planner", true, "orchestrator", "supervisor"},
		{"すすめて", "compactor", true, "orchestrator", "supervisor"},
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
	} {
		if _, reason := ClassifyRoleInContext(roles, prompt, false, "search", true); reason != want {
			t.Errorf("%q = %q, want %q", prompt, reason, want)
		}
	}
}

// The longest accepted prompt can repeat a name on one line.
func TestModelRequestInALongPaste(t *testing.T) {
	roles := DefaultTeam()
	start := time.Now()
	for _, text := range []string{"haiku ", "use haiku x ", "haikuを使ってx"} {
		long := strings.Repeat(text, 120_000/len(text))
		if _, reason := ClassifyRoleInContext(roles, long, false, "coding", true); reason != "continuing coding" {
			t.Errorf("%q repeated: %s", text, reason)
		}
	}
	if took := time.Since(start); took > 30*time.Second { // under a second without -race
		t.Errorf("took %v", took)
	}
	if _, reason := ClassifyRoleInContext(roles, strings.Repeat("説明。", 5000)+"opusに任せて", false, "coding", true); reason != "requested opus" {
		t.Error("missed the request after a long text:", reason)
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
	// Pi has no model that every user can reach, so Pi picks one.
	for _, want := range []string{"codex/gpt-6.3-astra", "claude/claude-opus-5-6", "agy/gemini-4-hydrogen", "pi"} {
		if !slices.Contains(strings.Split(targets, ","), want) {
			t.Errorf("targets missing %q: %s", want, targets)
		}
	}
	for _, want := range []string{
		"Lead Supervisor (orchestrator)",
		`- orchestrator (Orchestrator / Supervisor): target="codex/gpt-6.3-astra" [current]`,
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
	if r, _ := RouteRoleWithMode(custom, "オーケストレーターにお願い", false, "", false, OrchSupervisor); r.ID != "orchestrator" {
		t.Fatalf("missing orchestrator = %+v", r)
	}
	// Fallback role present when no model/provider matches anywhere.
	onlyCoding := []RoleSpec{{ID: "coding", Primary: MemberSpec{Provider: "codex", Model: "gpt-6.3-astra"}}}
	if r, _ := RouteRoleWithMode(onlyCoding, "use opus", false, "", false, OrchSupervisor); r.ID != "coding" || r.Primary.Model != "gpt-6.3-astra" {
		t.Fatalf("unmatched model fallback = %+v", r)
	}
	if r, _ := RouteRoleWithMode(onlyCoding, "use claude", false, "", false, OrchSupervisor); r.ID != "coding" || r.Primary.Provider != "codex" {
		t.Fatalf("unmatched provider fallback = %+v", r)
	}
	// promoteMember with primary unchanged.
	if got := promoteMember(onlyCoding[0], onlyCoding[0].Primary); got.Primary != onlyCoding[0].Primary {
		t.Fatalf("promoteMember mutated primary: %+v", got)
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
		got, _ := RouteRoleWithMode(roles, tc.prompt, false, "", false, OrchSupervisor)
		if got.ID != tc.wantRole || got.Primary.Provider != tc.wantProvider || got.Primary.Model != tc.wantModel {
			t.Errorf("RouteRoleWithMode(%q) = (%s, %s/%s), want (%s, %s/%s)",
				tc.prompt, got.ID, got.Primary.Provider, got.Primary.Model, tc.wantRole, tc.wantProvider, tc.wantModel)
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

func TestIndexWordFindsOverlappingAndEmptyWords(t *testing.T) {
	for _, tc := range []struct {
		text, word string
		start, pos int
	}{
		{"xa-a-a", "a-a", 0, 3},
		{"opus opus", "opus", 1, 5},
		{"xopus opusx", "opus", 0, -1},
		{"abc", "", 0, -1},
	} {
		if pos := indexWord(tc.text, tc.word, tc.start); pos != tc.pos {
			t.Errorf("indexWord(%q, %q, %d) = %d, want %d", tc.text, tc.word, tc.start, pos, tc.pos)
		}
	}
	if requests("、、", "") {
		t.Error("an empty name was requested")
	}
}
