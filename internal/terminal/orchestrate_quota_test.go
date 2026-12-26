package terminal

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestAgyQuotaFamilyRouting(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	reset := now.Add(time.Hour)
	api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		if q.Op == host.Usage {
			return host.Response{Usage: []usecase.Observation{{
				Target:   policy.Target{Provider: "agy", Profile: "work"},
				LimitsAt: now,
				Usage: agent.Usage{Limits: []agent.Quota{
					{Name: "3p-5h", UsedPercent: 99, ResetsAt: &reset},
					{Name: "gemini-5h", UsedPercent: 1, ResetsAt: &reset},
				}},
			}}}, nil
		}
		return host.Response{}, nil
	})
	var out, errOut bytes.Buffer
	c := Client{API: api, Out: &out, Err: &errOut, now: func() time.Time { return now }}
	roles := append(domain.DefaultTeam(),
		domain.RoleSpec{
			ID:      "thirdparty",
			Primary: domain.MemberSpec{Provider: "agy", Model: "claude-opus-5-6"},
			Fallback: []domain.MemberSpec{
				{Provider: "codex", Model: "gpt-6.3-astra"},
			},
		},
		domain.RoleSpec{
			ID:      "agydefault",
			Primary: domain.MemberSpec{Provider: "agy"},
			Fallback: []domain.MemberSpec{
				{Provider: "codex", Model: "gpt-6.3-astra"},
			},
		},
	)
	orch := newOrchestratorState(roles, true)
	orch.mode = domain.OrchDirect

	// Gemini model must NOT be blocked when only 3p-5h is saturated.
	d := dialogue{dir: "/repo"}
	c.routeOrchestrated(context.Background(), &d, &orch, "auth.go を実装してテスト追加")
	if d.provider != "agy" || d.model != "gemini-4-neon" {
		t.Fatalf("gemini model blocked by 3p-5h: got %s/%s, want agy/gemini-4-neon", d.provider, d.model)
	}

	// Third-party model on agy MUST fall back when 3p-5h is saturated.
	d3p := dialogue{dir: "/repo"}
	orch3p := newOrchestratorState(roles, true)
	c.routeOrchestrated(context.Background(), &d3p, &orch3p, "Please use the thirdparty role.")
	if d3p.provider != "codex" || d3p.model != "gpt-6.3-astra" {
		t.Fatalf("3p model on agy not blocked by 3p-5h: got %s/%s, want codex/gpt-6.3-astra", d3p.provider, d3p.model)
	}

	// Agy target without model MUST be blocked by either family.
	dDef := dialogue{dir: "/repo"}
	orchDef := newOrchestratorState(roles, true)
	c.routeOrchestrated(context.Background(), &dDef, &orchDef, "Please use the agydefault role.")
	if dDef.provider != "codex" || dDef.model != "gpt-6.3-astra" {
		t.Fatalf("agy without model not blocked by 3p-5h: got %s/%s, want codex/gpt-6.3-astra", dDef.provider, dDef.model)
	}

	// Account-wide stop on agy blocks Gemini models too.
	cStop := Client{
		API: fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
			if q.Op == host.Usage {
				return host.Response{Usage: []usecase.Observation{{
					Target: policy.Target{Provider: "agy", Profile: "work"},
					Ended:  now,
					Usage:  agent.Usage{Limit: &agent.StopLimit{Kind: agent.UsageLimit}},
				}}}, nil
			}
			return host.Response{}, nil
		}),
		Out: &out, Err: &errOut, now: func() time.Time { return now },
	}
	dStop := dialogue{dir: "/repo"}
	orchStop := newOrchestratorState(roles, true)
	orchStop.mode = domain.OrchDirect
	cStop.routeOrchestrated(context.Background(), &dStop, &orchStop, "auth.go を実装してテスト追加")
	if dStop.provider != "claude" || dStop.model != "claude-opus-5-6" {
		t.Fatalf("account-wide agy stop did not block gemini-4-neon: got %s/%s", dStop.provider, dStop.model)
	}
}

func TestRosterQuotaNotice(t *testing.T) {
	clock := time.Now().UTC().Truncate(time.Second)
	reset := clock.Add(72 * time.Minute)
	var usage []usecase.Observation
	api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		if q.Op == host.Usage {
			return host.Response{Usage: usage}, nil
		}
		return host.Response{}, nil
	})
	var out, errOut bytes.Buffer
	c := Client{API: api, Out: &out, Err: &errOut, ANSI: true, now: func() time.Time { return clock }}
	orch := newOrchestratorState(domain.DefaultTeam(), true)
	d := dialogue{dir: "/repo"}

	// 1. Single replaced model (inferred pause on agy/gemini-4-neon) prints one dim line.
	usage = []usecase.Observation{{
		Target: policy.Target{Provider: "agy", Profile: "work"},
		Pauses: []domain.QuotaPause{{Model: "gemini-4-neon", Kind: agent.UsageLimit, Until: reset, Inferred: true}},
	}}
	c.routeOrchestrated(context.Background(), &d, &orch, "plan the architecture")
	plain := withoutSGR(errOut.String())
	if !strings.Contains(plain, "agy/gemini-4-neon unavailable (quota") || !strings.Contains(plain, "coding uses claude/claude-opus-5-6") || !strings.Contains(plain, "1h12m") {
		t.Fatalf("missing quota roster notice: %q", plain)
	}
	if !strings.Contains(errOut.String(), "\x1b[2m") {
		t.Fatalf("expected dim styling on notice: %q", errOut.String())
	}

	// 2. Unchanged quota state on next turn (even as clock ticks) must not repeat the notice.
	errOut.Reset()
	clock = clock.Add(time.Minute)
	c.routeOrchestrated(context.Background(), &d, &orch, "continue the plan")
	plain2 := withoutSGR(errOut.String())
	if strings.Contains(plain2, "unavailable (quota") {
		t.Fatalf("repeated unchanged quota notice: %q", plain2)
	}

	// 3. Shared replaced model (writer + search share agy/gemini-4-hydrogen) merged into one line.
	errOut.Reset()
	usage = []usecase.Observation{{
		Target:   policy.Target{Provider: "agy", Profile: "work"},
		LimitsAt: clock,
		Usage:    agent.Usage{Limits: []agent.Quota{{Name: "gemini-5h", UsedPercent: 100}}},
	}}
	c.routeOrchestrated(context.Background(), &d, &orch, "continue the plan")
	plain3 := withoutSGR(errOut.String())
	var noticeLines []string
	for line := range strings.SplitSeq(strings.TrimSpace(plain3), "\n") {
		if strings.Contains(line, "unavailable (quota") {
			noticeLines = append(noticeLines, line)
		}
	}
	if len(noticeLines) != 1 {
		t.Fatalf("expected exactly one merged notice line, got %d: %q", len(noticeLines), plain3)
	}
	if !strings.Contains(noticeLines[0], "agy/gemini-4-hydrogen unavailable (quota)") ||
		!strings.Contains(noticeLines[0], "writer uses claude/claude-opus-5-6") ||
		!strings.Contains(noticeLines[0], "search uses claude/claude-haiku-5-5") {
		t.Fatalf("unexpected merged notice: %q", noticeLines[0])
	}

	// 4. Shared replaced model + same replacement merges roles ("orchestrator, review use ..."),
	// and dropped roles (no fallback available) report dropped.
	errOut.Reset()
	usage = []usecase.Observation{
		{Target: policy.Target{Provider: "codex"}, LimitsAt: clock, Usage: agent.Usage{Limits: []agent.Quota{{Name: "5h", UsedPercent: 100}}}},
	}
	c.routeOrchestrated(context.Background(), &d, &orch, "plan next")
	plain4 := withoutSGR(errOut.String())
	if !strings.Contains(plain4, "codex/gpt-6.3-astra unavailable (quota), orchestrator, review use claude/claude-opus-5-6") {
		t.Fatalf("expected merged orchestrator+review notice: %q", plain4)
	}

	// 5. Recovery clears notice state; disabled provider alone emits no quota notice.
	errOut.Reset()
	usage = nil
	off := false
	c.Settings = func() (domain.Settings, error) {
		return domain.Settings{Defaults: domain.Preferences{Providers: map[string]domain.ProviderPreferences{
			"agy": {Enabled: &off},
		}}}, nil
	}
	c.routeOrchestrated(context.Background(), &d, &orch, "plan next")
	if strings.Contains(withoutSGR(errOut.String()), "unavailable (quota") {
		t.Fatalf("disabled provider should not emit quota notice: %q", withoutSGR(errOut.String()))
	}

	// 6. Role dropped completely due to quota reports dropped.
	errOut.Reset()
	c.Settings = nil
	soloOrch := newOrchestratorState([]domain.RoleSpec{
		{ID: "orchestrator", Primary: domain.MemberSpec{Provider: "codex", Model: "gpt-6.3-astra"}},
		{ID: "coding", Primary: domain.MemberSpec{Provider: "agy", Model: "gemini-4-neon"}},
	}, true)
	usage = []usecase.Observation{{
		Target:   policy.Target{Provider: "agy"},
		LimitsAt: clock,
		Usage:    agent.Usage{Limits: []agent.Quota{{Name: "gemini-5h", UsedPercent: 100}}},
	}}
	c.routeOrchestrated(context.Background(), &d, &soloOrch, "plan")
	if !strings.Contains(withoutSGR(errOut.String()), "agy/gemini-4-neon unavailable (quota), coding dropped") {
		t.Fatalf("expected dropped notice: %q", withoutSGR(errOut.String()))
	}
}

func TestRouteOrchestratedExplicitFallbackModel(t *testing.T) {
	for _, tc := range []struct {
		prompt       string
		wantProvider string
		wantModel    string
	}{
		{"Use Opus for this task", "claude", "claude-opus-5-6"},
		{"Claude Code にお願いします", "claude", "claude-opus-5-6"},
		{"use pi", "pi", ""},
		{"use gpt-6-luna", "codex", "gpt-6-luna"},
	} {
		t.Run(tc.prompt, func(t *testing.T) {
			var out, errOut bytes.Buffer
			c := Client{Out: &out, Err: &errOut}
			orch := newOrchestratorState(domain.DefaultTeam(), true)
			d := dialogue{dir: "/repo"}
			c.routeOrchestrated(context.Background(), &d, &orch, tc.prompt)
			if d.provider != tc.wantProvider || d.model != tc.wantModel {
				t.Fatalf("routeOrchestrated(%q) = %s/%s, want %s/%s (err=%q)",
					tc.prompt, d.provider, d.model, tc.wantProvider, tc.wantModel, errOut.String())
			}
		})
	}
}

func TestRouteOrchestratedExplicitFallbackGuideAndQuotaNotice(t *testing.T) {
	for _, tc := range []struct {
		prompt     string
		wantRole   string
		wantTarget string
	}{
		{"Use Opus for this task", "coding", "claude/claude-opus-5-6"},
		{"use pi", "search", "pi"},
		{"use gpt-6-luna", "search", "codex/gpt-6-luna"},
	} {
		t.Run(tc.prompt, func(t *testing.T) {
			var out, errOut bytes.Buffer
			c := Client{Out: &out, Err: &errOut}
			orch := newOrchestratorState(domain.DefaultTeam(), true)
			d := dialogue{dir: "/repo"}
			_, _, guide := c.routeOrchestrated(context.Background(), &d, &orch, tc.prompt)
			wantLine := `target="` + tc.wantTarget + `" [current]`
			if !strings.Contains(guide, wantLine) {
				t.Fatalf("guide for %q missing %q:\n%s", tc.prompt, wantLine, guide)
			}
			if strings.Contains(withoutSGR(errOut.String()), "unavailable (quota") {
				t.Fatalf("unexpected quota notice for %q: %q", tc.prompt, withoutSGR(errOut.String()))
			}
			// Stored roles must remain unchanged for later turns.
			wantOrig, _ := domain.RoleByID(domain.DefaultTeam(), tc.wantRole)
			gotOrig, _ := domain.RoleByID(orch.roles, tc.wantRole)
			if gotOrig.Primary != wantOrig.Primary {
				t.Fatalf("stored role %s mutated to %+v, want %+v", tc.wantRole, gotOrig.Primary, wantOrig.Primary)
			}
		})
	}

	// Quota-blocked explicitly requested fallback must not emit a bogus quota notice
	// claiming the role's configured primary is unavailable.
	t.Run("quota-blocked explicit fallback emits no wrong quota notice", func(t *testing.T) {
		clock := time.Now().UTC().Truncate(time.Second)
		api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
			if q.Op == host.Usage {
				return host.Response{Usage: []usecase.Observation{{
					Target:   policy.Target{Provider: "claude"},
					LimitsAt: clock,
					Usage:    agent.Usage{Limits: []agent.Quota{{Name: "5h", UsedPercent: 100}}},
				}}}, nil
			}
			return host.Response{}, nil
		})
		var out, errOut bytes.Buffer
		c := Client{API: api, Out: &out, Err: &errOut, now: func() time.Time { return clock }}
		orch := newOrchestratorState(domain.DefaultTeam(), true)
		d := dialogue{dir: "/repo"}
		_, _, guide := c.routeOrchestrated(context.Background(), &d, &orch, "Use Opus for this task")
		if d.provider != "agy" || d.model != "gemini-4-neon" {
			t.Fatalf("got %s/%s, want agy/gemini-4-neon", d.provider, d.model)
		}
		if !strings.Contains(guide, `target="agy/gemini-4-neon" [current]`) {
			t.Fatalf("guide missing agy/gemini-4-neon [current]:\n%s", guide)
		}
		if strings.Contains(withoutSGR(errOut.String()), "coding uses") {
			t.Fatalf("wrong quota notice for coding: %q", withoutSGR(errOut.String()))
		}
	})
}
