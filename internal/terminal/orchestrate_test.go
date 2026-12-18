package terminal

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestEffortAndOrchFlagsAndCommands(t *testing.T) {
	// CLI launch flags --effort and --orch.
	l, err := parseLaunch(fixtureProjects{}, []string{"--orch", "--effort", "xhigh", "-p", "hi"})
	if err != nil || !l.orch || l.effort != policy.EffortXHigh {
		t.Fatalf("flags got (%+v, %v)", l, err)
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
	if !strings.Contains(out.String(), "現在の effort") {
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
	if !strings.Contains(errOut.String(), "選べません") {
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
	if !strings.Contains(errOut.String(), "/orch [on|off]") {
		t.Fatalf("bad /orch err=%q", errOut.String())
	}

	out.Reset()
	errOut.Reset()
	c.handleTeam(&orch, &d, "")
	if !strings.Contains(out.String(), "orchestrator") || !strings.Contains(out.String(), "search") {
		t.Fatalf("team list = %q", out.String())
	}
	c.handleTeam(&orch, &d, "set coding agy/gemini-4-neon-xhigh xhigh")
	if r, _ := domain.RoleByID(orch.roles, "coding"); r.Primary.Provider != "agy" || r.Primary.Effort != policy.EffortXHigh {
		t.Fatalf("team set failed: %+v", r)
	}
	c.handleTeam(&orch, &d, "use coding")
	if d.provider != "agy" || d.model != "gemini-4-neon-xhigh" || d.effort != policy.EffortXHigh {
		t.Fatalf("team use failed: %+v", d)
	}
	c.handleTeam(&orch, &d, "reset")
	if r, _ := domain.RoleByID(orch.roles, "coding"); r.Primary.Provider != "claude" {
		t.Fatalf("team reset failed: %+v", r)
	}
	for _, bad := range []string{"list extra", "set onlyone", "set coding bad/m", "set nope claude/opus", "use nope", "reset extra", "unknown"} {
		errOut.Reset()
		c.handleTeam(&orch, &d, bad)
		if errOut.Len() == 0 {
			t.Errorf("expected error for /team %q", bad)
		}
	}

	// Footer shows orch badge and effort.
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
	usageErr := false
	disabled := false
	api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		switch q.Op {
		case host.Usage:
			if usageErr {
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
					At:     policy.Anchor{Thread: "t1", Target: policy.Target{Provider: q.Submit.Provider, Model: q.Submit.Model}},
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
			if !disabled {
				return domain.Settings{}, nil
			}
			off := false
			return domain.Settings{Defaults: domain.Preferences{Providers: map[string]domain.ProviderPreferences{
				"agy": {Enabled: &off}, "claude": {Enabled: &off}, "codex": {Enabled: &off}, "pi": {Enabled: &off},
			}}}, nil
		},
		In: strings.NewReader(strings.Join([]string{
			"/orch on",
			"最新の日本のニュース教えて",            // search -> agy saturated -> falls back to claude/haiku (low)
			"auth.go を実装してテスト追加",       // coding -> claude/opus (high)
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
	// 1st: search fell back from saturated agy to claude/haiku (low).
	if calls[0].Provider != "claude" || calls[0].Model != "haiku" || calls[0].Effort != policy.EffortLow || !calls[0].Delegate || calls[0].DelegateTargets == "" || calls[0].TeamGuide == "" {
		t.Fatalf("search routing = %+v", calls[0])
	}
	// 2nd: coding routed to claude/opus (high).
	if calls[1].Provider != "claude" || calls[1].Model != "opus" || calls[1].Effort != policy.EffortHigh {
		t.Fatalf("coding routing = %+v", calls[1])
	}
	// 3rd: review routed to codex/gpt-6.3-astra (xhigh).
	if calls[2].Provider != "codex" || calls[2].Model != "gpt-6.3-astra" || calls[2].Effort != policy.EffortXHigh {
		t.Fatalf("review routing = %+v", calls[2])
	}

	// Edge cases: disabled all -> falls back to primary; usage error; plan mode drops delegation; rate-limit stop.
	disabled = true
	usageErr = true
	orch := newOrchestratorState([]domain.RoleSpec{{ID: "only", Primary: domain.MemberSpec{Provider: "pi", Model: "deepseek/deepseek-chat", Effort: policy.EffortLow}}}, true)
	d := dialogue{dir: "/repo", access: permissionChoice{plan: true}}
	targets, guide := c.routeOrchestrated(context.Background(), &d, &orch, "review this")
	if d.access.plan || d.provider != "pi" || targets == "" || guide == "" {
		t.Fatalf("fallback/plan-dropped edge = (%q, %q, %+v)", targets, guide, d)
	}
	// Plan-capable provider preserves plan mode and omits delegation.
	orchPlan := newOrchestratorState([]domain.RoleSpec{{ID: "orchestrator", Primary: domain.MemberSpec{Provider: "codex", Model: "gpt-6.3-astra", Effort: policy.EffortXHigh}}}, true)
	dPlan := dialogue{dir: "/repo", access: permissionChoice{plan: true}}
	if tg, gd := c.routeOrchestrated(context.Background(), &dPlan, &orchPlan, "設計して"); !dPlan.access.plan || tg != "" || gd != "" {
		t.Fatalf("plan mode should suppress delegation: (%q, %q, %+v)", tg, gd, dPlan)
	}
	// Off state returns empty.
	orch.enabled = false
	if tg, gd := c.routeOrchestrated(context.Background(), &d, &orch, "hi"); tg != "" || gd != "" {
		t.Fatalf("disabled orch returned (%q, %q)", tg, gd)
	}
	// Limit != nil marks provider saturated; nil API returns empty map.
	cNil := Client{}
	if len(cNil.saturatedProviders(context.Background())) != 0 {
		t.Fatal("nil API should return empty map")
	}
	cLim := Client{API: fakeAPI(func(context.Context, host.Request, host.Events) (host.Response, error) {
		return host.Response{Usage: []usecase.Observation{
			{Target: policy.Target{Provider: "codex"}, Usage: agent.Usage{Limit: &agent.StopLimit{Kind: agent.RateLimit}}},
		}}, nil
	})}
	if !cLim.saturatedProviders(context.Background())["codex"] {
		t.Fatal("rate-limited codex should be saturated")
	}
}
