package terminal

import (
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

func TestQuotaPauseChangesEntryAndDelegatedRolesTogether(t *testing.T) {
	var out strings.Builder
	ctx := t.Context()
	now := time.Now()
	primary := "gemini-4-neon"
	pause := domain.QuotaPause{Kind: agent.UsageLimit, Inferred: true, Model: primary + "-high", Until: now.Add(time.Minute)}
	rows := []usecase.Observation{{Target: policy.Target{Provider: "agy"}, Pauses: []domain.QuotaPause{pause}}}
	calls := 0
	c := Client{Err: &out, API: fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		if q.Op != host.Usage || q.Refresh || !q.CurrentProfiles {
			t.Fatal(q)
		}
		calls++
		return host.Response{Usage: rows}, nil
	})}
	d := dialogue{dir: "/work"}
	orch := newOrchestratorState(domain.DefaultTeam(), true)
	orch.mode = domain.OrchDirect
	role, targets, guide := c.routeOrchestrated(ctx, &d, &orch, "auth.go を実装してテスト追加")
	if calls != 1 || role.ID != "coding" || d.provider != "claude" || d.model != "claude-opus-5-6" || strings.Contains(targets, primary) || strings.Contains(guide, primary) || !strings.Contains(targets, "agy/gemini-4-hydrogen") || !strings.Contains(guide, "report_quota") || !strings.Contains(guide, "If unavailable, try") {
		t.Fatal(calls, d, targets, guide)
	}
	renderUsage(&out, rows[0], now)
	if !strings.Contains(out.String(), "supervisor report, "+pause.Model) {
		t.Fatal(out.String())
	}
	rows[0].Pauses[0].Until = now.Add(-time.Second)
	_, targets, _ = c.routeOrchestrated(ctx, &d, &orch, "auth.go を実装してテスト追加")
	if d.provider != "agy" || d.model != primary || !strings.Contains(targets, primary) {
		t.Fatal(d, targets)
	}
	for _, p := range []string{"agy", "claude", "codex"} {
		rows = append(rows, usecase.Observation{Target: policy.Target{Provider: p}, Pauses: []domain.QuotaPause{{Kind: agent.UsageLimit, Until: now.Add(time.Hour)}}})
	}
	role, targets, _ = c.routeOrchestrated(ctx, &d, &orch, "auth.go を実装してテスト追加")
	if strings.Contains(targets, "agy/") || strings.Contains(targets, "codex/") || strings.Contains(targets, "claude/") {
		t.Fatal(targets)
	}
	if _, err := c.sendWithFallback(ctx, &d, &orch, role, host.Request{Op: host.Send}, submissionOptions{}, nil); err == nil || !strings.Contains(err.Error(), "/usage --refresh") {
		t.Fatal(err)
	}
}
