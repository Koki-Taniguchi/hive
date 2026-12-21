package usecase_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestSupervisorQuotaReports(t *testing.T) {
	for _, kind := range []agent.LimitKind{agent.UsageLimit, agent.RateLimit} {
		t.Run(string(kind), func(t *testing.T) {
			ctx := t.Context()
			store := newStore(t)
			clock := time.Unix(1000, 0).UTC()
			ttl := 5 * time.Minute
			if kind == agent.RateLimit {
				ttl = time.Minute
			}
			now := func() time.Time { return clock }
			tools := open(t, store, nil)
			tools.Now = now
			var grant agent.Grant
			var report agent.ToolInput
			var hits int
			const model = "gemini-4-neon-high"
			const target = "agy/" + model
			s := open(t, store, func(ctx context.Context, req agent.Request, _ agent.Hooks) (agent.Result, error) {
				if req.Key != "parent" {
					hits++
					if req.Prompt == "with tools" {
						return agent.Result{Text: "quote", Activity: activity.Log{Items: []activity.Item{{Kind: activity.Read, Number: 1, State: activity.Completed}}}}, nil
					}
					// No fixed warning, recognized only if the supervisor explicitly reports it.
					return agent.Result{Text: "この契約で今使える分を使い切りました。"}, nil
				}
				grant = req.Grant
				submit := func(to, task string) (agent.Child, error) {
					return (*req.Delegate)(ctx, agent.ToolInput{Target: to, Task: task})
				}
				call := func(a agent.ToolInput) error { _, err := tools.CallTool(ctx, grant, "report_quota", a); return err }
				assertDenied := func(a agent.ToolInput) {
					t.Helper()
					if err := call(a); !errors.Is(err, usecase.ErrToolDenied) {
						t.Fatal(a, err)
					}
				}
				assertDenied(agent.ToolInput{Thread: "child-" + strings.Repeat("0", 32), Limit: kind})
				worked, err := submit(target, "with tools")
				if err != nil {
					t.Fatal(err)
				}
				assertDenied(agent.ToolInput{Thread: worked.Thread, Limit: kind})
				child, err := submit(target, "no tools")
				if err != nil || child.Status != "completed" {
					t.Fatal(child, err)
				}
				if n := len(readPauses(t, tools, "agy")); n != 0 {
					t.Fatal("text alone paused routing")
				}
				assertDenied(agent.ToolInput{Thread: child.Thread, Limit: agent.SpendLimit})
				report = agent.ToolInput{Thread: child.Thread, Limit: kind}
				if err := call(report); err != nil {
					t.Fatal(err)
				}
				until := now().Add(ttl)
				clock = clock.Add(time.Second)
				if err := call(report); err != nil {
					t.Fatal("duplicate", err)
				}
				if p := readPauses(t, tools, "agy"); len(p) != 1 || p[0].Model != model || !p[0].Inferred || !p[0].Until.Equal(until) {
					t.Fatal(p)
				}
				if cached, err := submit(target, "no tools"); err != nil || cached.Thread != child.Thread || hits != 2 {
					t.Fatal("lost receipt", cached, err, hits)
				}
				if blocked, err := submit(target, "a new task"); err != nil || blocked.Status != "failed" || blocked.Limit != kind || hits != 2 {
					t.Fatal("limited child launched", blocked, err, hits)
				}
				if blocked, err := submit("agy/gemini-4-neon", "new base ID"); err != nil || blocked.Status != "failed" || blocked.Limit != kind || hits != 2 {
					t.Fatal("new ID bypassed an existing pause", blocked, err, hits)
				}
				job, err := (*req.Delegate)(ctx, agent.ToolInput{Op: "spawn", Target: target, Task: "parallel"})
				if err != nil {
					t.Fatal(err)
				}
				batch, err := (*req.Delegate)(ctx, agent.ToolInput{Op: "wait", Threads: []string{job.Thread}})
				if err != nil || len(batch.Children) != 1 || batch.Children[0].Limit != kind || batch.Status != "partial" || hits != 2 {
					t.Fatal("blocked child reason", batch, err)
				}
				if _, err := submit("agy/gemini-4-hydrogen-medium", "other model"); err != nil || hits != 3 {
					t.Fatal("blocked other model", err, hits)
				}
				return agent.Result{Text: "done"}, nil
			})
			s.Now = now
			in := first("parent")
			in.Delegate, in.AutoDelegate, in.DelegateTargets = true, true, target+",agy/gemini-4-neon,agy/gemini-4-hydrogen-medium"
			send(t, s, in)
			if _, err := tools.CallTool(ctx, grant, "report_quota", report); !errors.Is(err, usecase.ErrToolDenied) {
				t.Fatal("stale grant", err)
			}
			fresh := open(t, store, nil)
			fresh.Now = now
			if len(readPauses(t, fresh, "agy")) != 1 {
				t.Fatal("pause lost across clients")
			}
			fresh.Agents = withProbe{nil, func(context.Context, string) (agent.Allowance, error) { return agent.Allowance{}, nil }}
			if rows, err := fresh.CheckUsage(ctx, "agy", true); err != nil || len(rows[0].Pauses) != 1 {
				t.Fatal("empty probe cleared pause", rows, err)
			}
			if kind == agent.UsageLimit {
				fresh.Agents = withProbe{nil, func(context.Context, string) (agent.Allowance, error) {
					return agent.Allowance{Windows: []agent.Quota{{Name: "pool", UsedPercent: 12}}}, nil
				}}
				if rows, err := fresh.CheckUsage(ctx, "agy", true); err != nil || len(rows[0].Pauses) != 0 {
					t.Fatal("positive refresh ignored", rows, err)
				}
			} else {
				clock = clock.Add(ttl - time.Second)
				if len(readPauses(t, fresh, "agy")) != 0 {
					t.Fatal("expired pause remained")
				}
			}
		})
	}
}

func readPauses(t *testing.T, s *usecase.Service, provider string) []domain.QuotaPause {
	t.Helper()
	rows, err := s.CheckUsage(t.Context(), provider, false)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	return rows[0].Pauses
}

func TestQuotaStopRetainsResetAcrossModelsAndProfiles(t *testing.T) {
	store := newStore(t)
	clock := time.Unix(100, 0).UTC()
	reset := clock.Add(2 * time.Hour)
	stop := &agent.StopLimit{Kind: agent.UsageLimit, Windows: []agent.LimitWindow{{Name: "short"}, {Name: "week", ResetsAt: &reset}}}
	s := open(t, store, func(_ context.Context, r agent.Request, _ agent.Hooks) (agent.Result, error) {
		if r.Key == "reject" {
			return agent.Result{Usage: agent.Usage{Limit: stop}}, stop
		}
		if r.Key == "budget" {
			b := &agent.StopLimit{Kind: agent.SessionBudget}
			return agent.Result{Usage: agent.Usage{Limit: b}}, b
		}
		return agent.Result{}, errors.New("ordinary failure")
	})
	s.Now = func() time.Time { return clock }
	reject := first("reject")
	reject.Provider = "codex"
	send(t, s, reject)
	clock = clock.Add(10 * time.Minute)
	reject.Key, reject.Model = "error", "next"
	send(t, s, reject)
	if p := readPauses(t, s, "codex"); len(p) != 1 || p[0].Inferred || !p[0].Until.Equal(reset) {
		t.Fatal(p)
	}
	reject.Key, reject.Provider = "budget", "claude"
	send(t, s, reject)
	if p := readPauses(t, s, "claude"); len(p) != 0 {
		t.Fatal("session budget blocked another run", p)
	}
	clock = reset
	if len(readPauses(t, s, "codex")) != 0 {
		t.Fatal("ignored reset")
	}
}

func TestSaturationExpiresAndRequiresEvidence(t *testing.T) {
	start := time.Unix(1000, 0).UTC()
	next := start.Add(time.Minute)
	for _, tc := range []struct {
		v    usecase.Observation
		want bool
	}{
		{usecase.Observation{Ended: start, Usage: agent.Usage{Limit: &agent.StopLimit{Kind: agent.RateLimit}}}, false},
		{usecase.Observation{Ended: start, Usage: agent.Usage{Limit: &agent.StopLimit{Kind: agent.UsageLimit}}}, true},
		{usecase.Observation{Ended: start, Usage: agent.Usage{Limit: &agent.StopLimit{Kind: agent.SessionBudget}}}, false},
		{usecase.Observation{Ended: start, Usage: agent.Usage{Limit: &agent.StopLimit{Kind: agent.UsageLimit}}, AccountAt: next, Allowed: new(true)}, false},
		{usecase.Observation{AccountAt: start, Allowed: new(false)}, true},
		{usecase.Observation{LimitsAt: start, Usage: agent.Usage{Limits: []agent.Quota{{UsedPercent: 95, ResetsAt: &next}}}}, false},
		{usecase.Observation{LimitsAt: start, Usage: agent.Usage{Limits: []agent.Quota{{UsedPercent: 96, ResetsAt: new(next.Add(time.Hour))}}}}, true},
		{usecase.Observation{LimitsAt: start.Add(-5 * time.Minute), Usage: agent.Usage{Limits: []agent.Quota{{UsedPercent: 100}}}}, false},
		{usecase.Observation{LimitsAt: start, Usage: agent.Usage{Limits: []agent.Quota{{UsedPercent: 90}}}}, false},
	} {
		if tc.v.Saturated(next) != tc.want {
			t.Fatal(tc)
		}
	}
}
