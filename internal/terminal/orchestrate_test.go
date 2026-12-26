package terminal

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestEffortAndOrchFlagsAndCommands(t *testing.T) {
	// CLI launch flags --effort, --orch, and --no-orch.
	l, err := parseLaunch(fixtureProjects{}, []string{"--orch", "--effort", "xhigh", "-p", "hi"})
	if err != nil || !l.orch || l.effort != policy.EffortXHigh {
		t.Fatalf("flags got (%+v, %v)", l, err)
	}
	lNo, err := parseLaunch(fixtureProjects{}, []string{"--no-orch"})
	if err != nil || !lNo.noOrch {
		t.Fatalf("--no-orch got (%+v, %v)", lNo, err)
	}
	if _, err := parseLaunch(fixtureProjects{}, []string{"--effort", "bad", "-p", "hi"}); err == nil {
		t.Fatal("expected invalid effort error")
	}
	if _, err := parseLaunch(fixtureProjects{}, []string{"--effort", "low", "--effort", "high", "-p", "hi"}); err == nil {
		t.Fatal("expected duplicate effort error")
	}

	// parseMemberSpec validation.
	for _, bad := range []struct{ spec, eff string }{
		{"unknown/m", ""},
		{"codex/", ""},
		{"codex/gpt-6.3-astra", "invalid"},
	} {
		if _, err := parseMemberSpec(bad.spec, bad.eff); err == nil {
			t.Errorf("expected error for %+v", bad)
		}
	}
	ms, err := parseMemberSpec("claude/Default", "high")
	if err != nil || ms.Provider != "claude" || ms.Model != "" || ms.Effort != policy.EffortHigh {
		t.Fatalf("parseMemberSpec = (%+v, %v)", ms, err)
	}

	// /effort cooked + interactive overlay.
	var out, errOut bytes.Buffer
	c := Client{ANSI: true, Out: &out, Err: &errOut}
	d := dialogue{provider: "claude", model: "opus", busy: "reject"}
	c.handleEffort(&d, "", context.Background(), lineinput.New(strings.NewReader(""), &errOut))
	if !strings.Contains(out.String(), "Current effort") {
		t.Fatalf("cooked effort help = %q", out.String())
	}
	c.handleEffort(&d, "xhigh", context.Background(), nil)
	if d.effort != policy.EffortXHigh || !strings.Contains(d.choice(), "[xhigh]") {
		t.Fatalf("effort xhigh: d=%+v choice=%q", d, d.choice())
	}
	c.handleEffort(&d, "default", context.Background(), nil)
	if d.effort != "" {
		t.Fatalf("effort default: %+v", d)
	}
	c.handleEffort(&d, "bad", context.Background(), nil)
	if !strings.Contains(errOut.String(), "invalid effort") {
		t.Fatalf("bad effort err=%q", errOut.String())
	}

	// Interactive /effort overlay: select 2nd item (low) with Down+Enter, then Esc cancel.
	c.Raw = func() (func(), error) { return func() {}, nil }
	c.handleEffort(&d, "", context.Background(), lineinput.New(strings.NewReader("\x1b[B\r"), &errOut))
	if d.effort != policy.EffortLow {
		t.Fatalf("overlay effort = %q", d.effort)
	}
	c.handleEffort(&d, "", context.Background(), lineinput.New(strings.NewReader("\x1b"), &errOut))
	if d.effort != policy.EffortLow {
		t.Fatalf("esc should keep effort, got %q", d.effort)
	}

	// /orch toggle and /team management.
	orch := newOrchestratorState(domain.DefaultTeam(), false)
	out.Reset()
	errOut.Reset()
	c.handleOrch(&orch, &d, "")
	if !orch.enabled {
		t.Fatal("expected orch enabled")
	}
	c.handleOrch(&orch, &d, "off")
	if orch.enabled {
		t.Fatal("expected orch disabled")
	}
	c.handleOrch(&orch, &d, "on")
	c.handleOrch(&orch, &d, "bad")
	if !strings.Contains(errOut.String(), "/orch [on|off|mode supervisor|direct]") {
		t.Fatalf("bad /orch err=%q", errOut.String())
	}

	var savedRoles []string
	var saveErr error
	c.SaveRole = func(_ context.Context, roleID string, spec *domain.MemberSpec) error {
		if saveErr != nil {
			return saveErr
		}
		if spec == nil {
			savedRoles = append(savedRoles, "reset:"+roleID)
		} else {
			savedRoles = append(savedRoles, roleID+"="+spec.String())
		}
		return nil
	}
	ctx := context.Background()
	out.Reset()
	errOut.Reset()
	c.handleTeam(ctx, &orch, &d, "")
	if !strings.Contains(out.String(), "orchestrator") || !strings.Contains(out.String(), "planner") || !strings.Contains(out.String(), "writer") || !strings.Contains(out.String(), "search") {
		t.Fatalf("team list = %q", out.String())
	}
	c.handleTeam(ctx, &orch, &d, "set coding agy/gemini-4-neon-xhigh xhigh")
	if r, _ := domain.RoleByID(orch.roles, "coding"); r.Primary.Provider != "agy" || r.Primary.Effort != policy.EffortXHigh {
		t.Fatalf("team set failed: %+v", r)
	}
	if len(savedRoles) != 1 || !strings.Contains(savedRoles[0], "coding=agy/gemini-4-neon") {
		t.Fatalf("savedRoles = %v", savedRoles)
	}
	c.handleTeam(ctx, &orch, &d, "use coding")
	if orch.enabled || d.provider != "agy" || d.model != "gemini-4-neon" || d.effort != policy.EffortXHigh {
		t.Fatalf("team use failed: %+v", d)
	}
	c.handleTeam(ctx, &orch, &d, "reset")
	if r, _ := domain.RoleByID(orch.roles, "coding"); r.Primary.Provider != "agy" || r.Primary.Model != "gemini-4-neon" || r.Primary.Effort != policy.EffortHigh {
		t.Fatalf("team reset failed: %+v", r)
	}
	if len(savedRoles) != 2 || savedRoles[1] != "reset:" {
		t.Fatalf("savedRoles after reset = %v", savedRoles)
	}
	// Save errors warn without crashing.
	saveErr = errors.New("disk full")
	errOut.Reset()
	c.handleTeam(ctx, &orch, &d, "set writer claude/opus high")
	c.handleTeam(ctx, &orch, &d, "reset")
	if !strings.Contains(errOut.String(), "Failed to save settings") || !strings.Contains(errOut.String(), "Failed to reset settings") {
		t.Fatalf("expected save/reset warnings, got %q", errOut.String())
	}
	saveErr = nil
	for _, bad := range []string{"list extra", "set onlyone", "set coding bad/m", "set nope claude/opus", "use nope", "reset extra", "unknown"} {
		errOut.Reset()
		c.handleTeam(ctx, &orch, &d, bad)
		if errOut.Len() == 0 {
			t.Errorf("expected error for /team %q", bad)
		}
	}

	// Footer shows orch badge and effort.
	c.handleOrch(&orch, &d, "on")
	orch.lastRole = "coding"
	d.effort = policy.EffortHigh
	footer := c.composerFooter(d, statusSummary{}, orch, 0, 140)
	if !strings.Contains(footer, "✦ orch:coding") || !strings.Contains(footer, "effort:high") {
		t.Fatalf("footer = %q", footer)
	}
}

func TestOrchestratedRoutingQuotaFallbackAndREPLFlow(t *testing.T) {
	var out, errOut bytes.Buffer
	var calls []usecase.Submit
	// A prepared start may still be reading when the REPL has returned.
	var usageErr, disabled atomic.Bool
	api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		switch q.Op {
		case host.Usage:
			if usageErr.Load() {
				return host.Response{}, errors.New("no usage")
			}
			// Mark agy as saturated (98% used) and claude as rate-limited to exercise fallback chain.
			return host.Response{Usage: []usecase.Observation{
				{Target: policy.Target{Provider: "agy"}, Usage: agent.Usage{Limits: []agent.Quota{{Name: "5h", UsedPercent: 98}}}},
			}}, nil
		case host.Send:
			calls = append(calls, q.Submit)
			return host.Response{Outcome: &usecase.Outcome{
				Turn: domain.Turn{
					Key:    q.Submit.Key,
					Status: domain.Completed,
					Route:  policy.Fresh,
					At:     policy.Anchor{Thread: q.Submit.ThreadID(), Target: policy.Target{Provider: q.Submit.Provider, Model: q.Submit.Model}},
					Reply:  agent.Result{Text: "ok"},
				},
			}}, nil
		}
		return host.Response{}, nil
	})
	c := Client{
		Projects:     fixtureProjects{},
		API:          api,
		ANSI:         true,
		Interactive:  true,
		Capabilities: func(p string) agent.Capabilities { return agent.Capabilities{Plan: p == "codex" || p == "claude"} },
		Settings: func() (domain.Settings, error) {
			if !disabled.Load() {
				return domain.Settings{}, nil
			}
			off := false
			return domain.Settings{Defaults: domain.Preferences{Providers: map[string]domain.ProviderPreferences{
				"agy": {Enabled: &off}, "claude": {Enabled: &off}, "codex": {Enabled: &off}, "pi": {Enabled: &off},
			}}}, nil
		},
		In: strings.NewReader(strings.Join([]string{
			"/orch mode direct",
			"最新の日本のニュース教えて",      // search -> agy saturated -> falls back to claude/haiku (low)
			"auth.go を実装してテスト追加", // coding -> claude/opus (high)
			"この差分をレビューしてバグを見つけて", // review -> codex/gpt-6.3-astra (xhigh)
			"/effort xhigh",
			"/team",
			"/exit",
		}, "\r") + "\r"),
		Out:   &out,
		Err:   &errOut,
		Raw:   func() (func(), error) { return func() {}, nil },
		Width: func() int { return 120 },
	}
	in := lineinput.New(c.In, c.Err)
	if err := c.repl(context.Background(), launch{dir: "/repo", provider: "codex"}, in); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 3 {
		t.Fatalf("expected 3 routed calls, got %d", len(calls))
	}
	// 1st: search fell back from saturated agy to claude/claude-haiku-5-5 (low).
	if calls[0].Provider != "claude" || calls[0].Model != "claude-haiku-5-5" || calls[0].Effort != policy.EffortLow || !calls[0].Delegate || calls[0].DelegateTargets == "" || calls[0].TeamGuide == "" {
		t.Fatalf("search routing = %+v", calls[0])
	}
	// 2nd: coding routed to claude/claude-opus-5-6 (high).
	if calls[1].Provider != "claude" || calls[1].Model != "claude-opus-5-6" || calls[1].Effort != policy.EffortHigh {
		t.Fatalf("coding routing = %+v", calls[1])
	}
	// 3rd: review routed to codex/gpt-6.3-astra (xhigh).
	if calls[2].Provider != "codex" || calls[2].Model != "gpt-6.3-astra" || calls[2].Effort != policy.EffortXHigh {
		t.Fatalf("review routing = %+v", calls[2])
	}

	// Edge cases: disabled all -> falls back to primary; usage error; plan mode drops delegation; rate-limit stop.
	disabled.Store(true)
	usageErr.Store(true)
	orch := newOrchestratorState([]domain.RoleSpec{{ID: "only", Primary: domain.MemberSpec{Provider: "pi", Model: "deepseek/deepseek-chat", Effort: policy.EffortLow}}}, true)
	d := dialogue{dir: "/repo", access: permissionChoice{plan: true}}
	_, targets, guide := c.routeOrchestrated(context.Background(), &d, &orch, "review this")
	// With every provider disabled there must be no delegation targets. A plan
	// never turns into a normal run, even if no member supports it.
	if !d.access.plan || d.provider != "pi" || targets != "" || guide != "" {
		t.Fatalf("fallback/plan-dropped edge = (%q, %q, %+v)", targets, guide, d)
	}
	// Plan-capable provider preserves plan mode and omits delegation.
	orchPlan := newOrchestratorState([]domain.RoleSpec{{ID: "orchestrator", Primary: domain.MemberSpec{Provider: "codex", Model: "gpt-6.3-astra", Effort: policy.EffortXHigh}}}, true)
	dPlan := dialogue{dir: "/repo", access: permissionChoice{plan: true}}
	if _, tg, gd := c.routeOrchestrated(context.Background(), &dPlan, &orchPlan, "設計して"); !dPlan.access.plan || tg != "" || gd != "" {
		t.Fatalf("plan mode should suppress delegation: (%q, %q, %+v)", tg, gd, dPlan)
	}
	// Off state returns empty.
	orch.enabled = false
	if role, tg, gd := c.routeOrchestrated(context.Background(), &d, &orch, "hi"); role.ID != "" || tg != "" || gd != "" {
		t.Fatalf("disabled orch returned (%+v, %q, %q)", role, tg, gd)
	}
	// Limit != nil blocks the provider; without an API nothing is blocked.
	codex := domain.MemberSpec{Provider: "codex", Model: "gpt-6.3-astra"}
	if (Client{}).loadQuota(context.Background()).skips(codex) {
		t.Fatal("nil API should block nothing")
	}
	cLim := Client{API: fakeAPI(func(context.Context, host.Request, host.Events) (host.Response, error) {
		return host.Response{Usage: []usecase.Observation{
			{Target: policy.Target{Provider: "codex"}, Usage: agent.Usage{Limit: &agent.StopLimit{Kind: agent.RateLimit}}},
		}}, nil
	})}
	if !cLim.loadQuota(context.Background()).skips(codex) {
		t.Fatal("rate-limited codex should be blocked")
	}
}

func TestDefaultOrchAutoEnableModelPauseAndRuntimeFallback(t *testing.T) {
	var out, errOut bytes.Buffer
	var seen []string
	api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		switch q.Op {
		case host.Usage:
			return host.Response{}, nil
		case host.Send:
			seen = append(seen, q.Submit.Provider+"/"+q.Submit.Model)
			switch q.Submit.Provider {
			case "agy":
				return host.Response{}, agent.ErrNotInstalled
			case "claude":
				if q.Submit.Model == "claude-haiku-5-5" {
					return host.Response{Outcome: &usecase.Outcome{
						Turn: domain.Turn{
							Key:    q.Submit.Key,
							Status: domain.Failed,
							At:     policy.Anchor{Thread: q.Submit.ThreadID(), Target: policy.Target{Provider: "claude", Model: "claude-haiku-5-5"}},
							Reply:  agent.Result{Usage: agent.Usage{Limit: &agent.StopLimit{Kind: agent.RateLimit}}},
						},
					}}, nil
				}
			}
			return host.Response{Outcome: &usecase.Outcome{
				Turn: domain.Turn{
					Key:    q.Submit.Key,
					Status: domain.Completed,
					Route:  policy.Fresh,
					At:     policy.Anchor{Thread: q.Submit.ThreadID(), Target: policy.Target{Provider: q.Submit.Provider, Model: q.Submit.Model}},
					Reply:  agent.Result{Text: "done"},
				},
			}}, nil
		}
		return host.Response{}, nil
	})
	off := false
	c := Client{
		Projects:    fixtureProjects{},
		API:         api,
		DefaultOrch: true,
		ANSI:        true,
		Settings: func() (domain.Settings, error) {
			return domain.Settings{Defaults: domain.Preferences{Providers: map[string]domain.ProviderPreferences{
				"pi": {Enabled: &off},
			}}}, nil
		},
		In: strings.NewReader(strings.Join([]string{
			"最新のAIニュースを調べて",              // search: agy (ErrNotInstalled) -> claude/haiku (RateLimit) -> codex/gpt-6.0-luna (ok)
			"Hydrogenで日本語の文章を書いて",        // explicit writer: agy (ErrNotInstalled) -> claude/opus (ok)
			"/model codex/gpt-6.3-astra", // pauses orch
			"hello fixed",                // fixed codex
			"/exit",
		}, "\n") + "\n"),
		Out: &out,
		Err: &errOut,
	}
	in := lineinput.New(c.In, c.Err)
	if err := c.repl(context.Background(), launch{dir: "/repo"}, in); err != nil {
		t.Fatal(err)
	}
	want := []string{"agy/gemini-4-hydrogen", "claude/claude-haiku-5-5", "codex/gpt-6-luna", "agy/gemini-4-hydrogen", "claude/claude-opus-5-6", "codex/gpt-6.3-astra"}
	if strings.Join(seen, ",") != strings.Join(want, ",") {
		t.Fatalf("seen=%v want=%v err=%s", seen, want, errOut.String())
	}
	if !strings.Contains(errOut.String(), "falling back") || !strings.Contains(errOut.String(), "orchestration paused") {
		t.Fatalf("expected fallback and pause notices, err=%q", errOut.String())
	}

	// shouldFallback covers StopLimit errors, IPC string errors, and non-fallback errors.
	if !shouldFallback(host.Response{}, &agent.StopLimit{Kind: agent.RateLimit}) {
		t.Fatal("StopLimit error should fallback")
	}
	if !shouldFallback(host.Response{}, errors.New("wrapped: "+agent.ErrNotInstalled.Error())) {
		t.Fatal("IPC ErrNotInstalled string should fallback")
	}
	if shouldFallback(host.Response{}, errors.New("ordinary error")) {
		t.Fatal("ordinary error should not fallback")
	}

	// sendWithFallback error path when all candidates fail.
	cFail := Client{
		API: fakeAPI(func(context.Context, host.Request, host.Events) (host.Response, error) {
			return host.Response{}, usecase.ErrProviderDisabled
		}),
		Out: &out,
		Err: &errOut,
	}
	dFail := dialogue{dir: "/repo", provider: "codex", model: "m1", access: permissionChoice{plan: true}}
	orchFail := newOrchestratorState(domain.DefaultTeam(), true)
	roleFail := domain.RoleSpec{
		ID:      "r",
		Primary: domain.MemberSpec{Provider: "codex", Model: "m1"},
		Fallback: []domain.MemberSpec{
			{Provider: "pi", Model: "m2"},
		},
	}
	if _, err := cFail.sendWithFallback(context.Background(), &dFail, &orchFail, roleFail, host.Request{Op: host.Send, Submit: usecase.Submit{Delegate: true, Text: "hi"}}, submissionOptions{key: "k1"}, nil); !errors.Is(err, usecase.ErrProviderDisabled) {
		t.Fatalf("expected ErrProviderDisabled, got %v", err)
	}
}

func TestDefaultOrchRemainsOnWithSettingsDefaultAndInitialPrompt(t *testing.T) {
	var seen []string
	var out, errOut bytes.Buffer
	api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		if q.Op == host.Send {
			seen = append(seen, q.Submit.Provider+"/"+q.Submit.Model)
			return host.Response{Outcome: &usecase.Outcome{Turn: domain.Turn{
				Key:    q.Submit.Key,
				At:     policy.Anchor{Thread: q.Submit.ThreadID()},
				Status: domain.Completed,
				Reply:  agent.Result{Text: "ok"},
			}}}, nil
		}
		return host.Response{}, nil
	})
	c := Client{
		Projects:    fixtureProjects{},
		API:         api,
		DefaultOrch: true,
		Interactive: true,
		ANSI:        true,
		Settings: func() (domain.Settings, error) {
			return domain.Settings{Defaults: domain.Preferences{Provider: "codex"}}, nil
		},
		In:  strings.NewReader("/orch\n/exit\n"),
		Out: &out,
		Err: &errOut,
	}
	if _, _, err := c.start(context.Background(), []string{"search latest AI news"}); err != nil {
		t.Fatalf("start with DefaultOrch failed: %v", err)
	}
	plainOut := withoutSGR(out.String())
	if !strings.Contains(plainOut, "✦ orch") || !strings.Contains(plainOut, "Orchestration disabled") {
		t.Fatalf("expected orch ON by default even with settings.Provider=codex, got:\n%s", plainOut)
	}
	if len(seen) != 1 || !strings.HasPrefix(seen[0], "agy/") {
		t.Fatalf("expected initial prompt routed to search specialist (agy), got %v", seen)
	}

	// Explicit --provider claude turns default orch off (so /orch enables it).
	out.Reset()
	c.In = strings.NewReader("/orch\n/exit\n")
	if _, _, err := c.start(context.Background(), []string{"--provider", "claude"}); err != nil {
		t.Fatalf("start with explicit --provider failed: %v", err)
	}
	if !strings.Contains(withoutSGR(out.String()), "Orchestration enabled") {
		t.Fatalf("expected explicit --provider to disable default orch, got:\n%s", withoutSGR(out.String()))
	}
}

func TestOrchestratedContinuationStaysOnRoleAndHonorsExplicitModelRequest(t *testing.T) {
	var out, errOut bytes.Buffer
	c := Client{Out: &out, Err: &errOut}
	orch := newOrchestratorState(domain.DefaultTeam(), true)
	d := dialogue{dir: "/repo"}

	// Turn 1: long orchestration prompt -> orchestrator (codex/gpt-6.3-astra).
	role, _, _ := c.routeOrchestrated(context.Background(), &d, &orch, "brew install できるようにして欲しい。Koki-Taniguchi配下にはhomebrew-tap repoある")
	if role.ID != "orchestrator" || d.provider != "codex" || d.model != "gpt-6.3-astra" {
		t.Fatalf("turn 1 = (%s, %s/%s)", role.ID, d.provider, d.model)
	}
	// Mark thread active.
	d.id = "thread-1"

	// Turn 2: short continuation "すすめて" must NOT downgrade to fast (haiku).
	role, _, _ = c.routeOrchestrated(context.Background(), &d, &orch, "すすめて")
	if role.ID != "orchestrator" || d.provider != "codex" || d.model != "gpt-6.3-astra" {
		t.Fatalf("turn 2 continuation downgraded to (%s, %s/%s)", role.ID, d.provider, d.model)
	}

	// Even if previous role was fast, "Astraに任せて" immediately switches to orchestrator.
	orch.lastRole = "fast"
	role, _, _ = c.routeOrchestrated(context.Background(), &d, &orch, "Astraに任せて")
	if role.ID != "orchestrator" || d.provider != "codex" || d.model != "gpt-6.3-astra" {
		t.Fatalf("explicit Astra request routed to (%s, %s/%s)", role.ID, d.provider, d.model)
	}
}

func TestPlannerTeamConfigSyncOverridesResetAndExclusions(t *testing.T) {
	var out, errOut bytes.Buffer
	var saved []string
	c := Client{
		Out: &out,
		Err: &errOut,
		SaveRole: func(_ context.Context, roleID string, spec *domain.MemberSpec) error {
			if spec == nil {
				saved = append(saved, "reset:"+roleID)
			} else {
				saved = append(saved, roleID+"="+spec.String())
			}
			return nil
		},
	}
	ctx := context.Background()
	d := dialogue{dir: "/repo", provider: "codex"}
	orch := newOrchestratorState(domain.DefaultTeam(), true)

	// 1. /team list includes planner and default planner matches orchestrator + ReadOnly.
	c.handleTeam(ctx, &orch, &d, "list")
	if !strings.Contains(out.String(), "planner") {
		t.Fatalf("expected planner in /team list output: %q", out.String())
	}
	planRole, _ := domain.RoleByID(orch.roles, "planner")
	orchRole, _ := domain.RoleByID(orch.roles, "orchestrator")
	if !planRole.ReadOnly || planRole.Primary != orchRole.Primary {
		t.Fatalf("default planner mismatch: plan=%+v orch=%+v", planRole, orchRole)
	}

	// 2. Changing orchestrator syncs planner (and compactor) when not independently configured.
	c.handleTeam(ctx, &orch, &d, "set orchestrator claude/opus high")
	planRole, _ = domain.RoleByID(orch.roles, "planner")
	compRole := c.resolveCompactorRole(&orch, d.dir)
	wantOrch := domain.MemberSpec{Provider: "claude", Model: "opus", Effort: policy.EffortHigh}
	if !planRole.ReadOnly || planRole.Primary != wantOrch || compRole.Primary != wantOrch {
		t.Fatalf("helpers did not follow orchestrator: plan=%+v comp=%+v", planRole, compRole)
	}

	// 3. Explicitly setting planner to the SAME primary as orchestrator marks it independent;
	// subsequent orchestrator changes must NOT overwrite planner.
	c.handleTeam(ctx, &orch, &d, "set planner claude/opus high")
	c.handleTeam(ctx, &orch, &d, "set orchestrator agy/gemini-4-neon medium")
	planRole, _ = domain.RoleByID(orch.roles, "planner")
	compRole = c.resolveCompactorRole(&orch, d.dir)
	if !planRole.ReadOnly || planRole.Primary != wantOrch {
		t.Fatalf("explicitly configured planner (same primary) was overwritten by orchestrator change: %+v", planRole)
	}
	if compRole.Primary != (domain.MemberSpec{Provider: "agy", Model: "gemini-4-neon", Effort: policy.EffortMedium}) {
		t.Fatalf("unconfigured compactor should still follow orchestrator: %+v", compRole)
	}

	// 4. /team reset restores defaults and re-enables orchestrator -> planner inheritance.
	c.handleTeam(ctx, &orch, &d, "reset")
	c.handleTeam(ctx, &orch, &d, "set orchestrator claude/opus medium")
	planRole, _ = domain.RoleByID(orch.roles, "planner")
	if !planRole.ReadOnly || planRole.Primary != (domain.MemberSpec{Provider: "claude", Model: "opus", Effort: policy.EffortMedium}) {
		t.Fatalf("planner did not resume inheriting after /team reset: %+v", planRole)
	}
	if len(saved) < 2 || saved[len(saved)-2] != "reset:" {
		t.Fatalf("unexpected SaveRole history: %v", saved)
	}

	// 5. Settings-loaded explicit planner override (even matching default orchestrator primary)
	// stays independent when orchestrator is later changed via /team set.
	defaultOrch := domain.DefaultTeam()[0]
	customFB := []domain.MemberSpec{{Provider: "pi", Model: "deepseek/deepseek-chat", Effort: policy.EffortLow}}
	cSettings := Client{
		Out: &out,
		Err: &errOut,
		Settings: func() (domain.Settings, error) {
			return domain.Settings{
				Defaults: domain.Preferences{
					Team: domain.TeamConfig{Roles: map[string]domain.RoleSpec{
						"planner": {Primary: defaultOrch.Primary, Fallback: customFB},
					}},
				},
			}, nil
		},
	}
	orchFromSettings := newOrchestratorState(domain.DefaultTeam(), true)
	cSettings.handleTeam(ctx, &orchFromSettings, &d, "set orchestrator claude/opus high")
	planLoaded, _ := domain.RoleByID(orchFromSettings.roles, "planner")
	if !planLoaded.ReadOnly || planLoaded.Primary != defaultOrch.Primary || len(planLoaded.Fallback) != 1 || planLoaded.Fallback[0] != customFB[0] {
		t.Fatalf("settings-configured planner pinned to default orchestrator primary was overwritten: %+v", planLoaded)
	}

	// The roster excludes planner even when planner has a unique available provider/model.
	off := false
	cfgOnlyPi := domain.Settings{Defaults: domain.Preferences{Providers: map[string]domain.ProviderPreferences{
		"codex": {Enabled: &off}, "claude": {Enabled: &off}, "agy": {Enabled: &off},
	}}}
	onlyPlannerAvail := []domain.RoleSpec{
		{ID: "orchestrator", Primary: defaultOrch.Primary},
		{ID: "planner", ReadOnly: true, Primary: domain.MemberSpec{Provider: "pi", Model: "planner-unique"}},
	}
	if tg, gd, _, _ := (quotaState{}).rosterNotice(onlyPlannerAvail, &d, cfgOnlyPi, "orchestrator"); tg != "" || gd != "" {
		t.Fatalf("planner should not produce a delegation roster: targets=%q guide=%q", tg, gd)
	}
}
