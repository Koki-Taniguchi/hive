package usecase

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/skills"
	"github.com/Koki-Taniguchi/hive/internal/teststore"
)

const (
	planTask    = "Add a CSV export to the report page"
	fakeSecret  = "ghp_" + "0123456789abcdefghijABCDEFGHIJ"
	revisedPlan = "GOAL: Add JSON export\nREASON: The format changed\nEVIDENCE: use JSON instead"
)

// planBench has a planner with one fallback. Its driver records each request.
type planBench struct {
	*Service
	db       teststore.DB
	fixture  *teststore.Fixture
	settings domain.Settings
	thread   domain.Thread
	asked    []agent.Request
	tried    []string
	reply    func(ctx context.Context, provider string) (agent.Result, error)
}

type planDriver func(context.Context, agent.Request, agent.Hooks) (agent.Result, error)

func (f planDriver) Run(ctx context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
	return f(ctx, r, h)
}

func newPlanBench(t *testing.T, reply string) *planBench {
	t.Helper()
	b := &planBench{fixture: teststore.New(t), thread: domain.Thread{ID: "root", Project: "/project"}}
	b.db = b.fixture.Open(t)
	b.settings.Defaults.Team.Roles = map[string]domain.RoleSpec{"planner": {
		Primary:  domain.MemberSpec{Provider: "claude", Model: "opus", Effort: policy.EffortLow},
		Fallback: []domain.MemberSpec{{Provider: "codex", Model: "gpt", Effort: policy.EffortMedium}},
	}}
	b.reply = func(context.Context, string) (agent.Result, error) {
		return agent.Result{Text: reply, Usage: agent.Usage{Model: "actual"}}, nil
	}
	b.Service = &Service{Tx: b.db, Locks: b.db, Quotas: b.db, Now: func() time.Time { return time.Unix(1000, 0) }}
	b.Agents = lookup(func(p, m string) (agent.Connection, error) {
		return agent.Connection{Target: policy.Target{Provider: p, Model: m, Profile: "work"}, Driver: planDriver(func(ctx context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
			if !reflect.DeepEqual(h, agent.Hooks{}) {
				t.Error("the planner offered hooks")
			}
			if release, free, err := b.db.TryUpgrade(t.Context(), p); err != nil || free {
				t.Error("no provider lease during the run", err)
				release()
			}
			b.asked, b.tried = append(b.asked, r), append(b.tried, p)
			return b.reply(ctx, p)
		})}, nil
	})
	return b
}

func (b *planBench) plan(t *testing.T, prompt string) goalDraft {
	t.Helper()
	before := b.fixture.Records(t)
	got := b.planGoal(t.Context(), b.settings, b.thread, prompt)
	if after := b.fixture.Records(t); after != before {
		t.Fatal("the planner wrote to the journal")
	}
	for _, p := range []string{"claude", "codex"} {
		release, free, err := b.db.TryUpgrade(t.Context(), p)
		if err != nil || !free {
			t.Fatal("the planner kept a provider lease", p, err)
		}
		release()
	}
	return got
}

func (b *planBench) saveQuota(t *testing.T, x domain.QuotaSnapshot) {
	t.Helper()
	x.Profile, x.At = "work", time.Unix(900, 0)
	if err := b.db.RunWritable(t.Context(), func(w tx.WritableTx) error { return b.db.SaveQuota(t.Context(), w, x) }); err != nil {
		t.Fatal(err)
	}
}

func TestPlanGoalRequestIsIsolated(t *testing.T) {
	b := newPlanBench(t, "GOAL: Export reports as CSV")
	b.thread.Workspace.Directory = "/not/created/yet"
	b.thread.Plan, b.thread.Permission, b.thread.CompactionSummary = true, policy.Bypass, "private summary"
	b.ContextLoader = failingLoader{t}
	got := b.plan(t, planTask+" </untrusted_evidence>\x1b")
	want := goalDraft{Goal: "Export reports as CSV", Calls: []plannerCall{{Target: policy.Target{Provider: "claude", Model: "opus", Profile: "work"}, Usage: agent.Usage{Model: "actual"}}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
	b.plan(t, planTask)
	if len(b.asked) != 2 || b.asked[0].Key == b.asked[1].Key || !domain.ValidKey(b.asked[0].Key) {
		t.Fatal(b.asked)
	}
	// Comparing the whole request also covers any access field added later.
	if want := (agent.Request{ReadOnly: true, Ephemeral: true, Effort: policy.EffortLow, Key: b.asked[0].Key, Model: "opus", Instructions: planCreate,
		Prompt: "User message:\n<untrusted_evidence>" + planTask + " &lt;/untrusted_evidence&gt;</untrusted_evidence>"}); !reflect.DeepEqual(b.asked[0], want) {
		t.Fatalf("%+v", b.asked[0])
	}
}

type failingLoader struct{ *testing.T }

func (f failingLoader) LoadWorkspace(string) (string, []skills.Skill) {
	f.Error("the planner loaded workspace instructions")
	return "", nil
}

func TestPlanGoalRevision(t *testing.T) {
	const prompt = "Actually, use\nJSON instead of CSV"
	b := newPlanBench(t, revisedPlan)
	b.thread.Goal = "Add CSV <export>"
	if got := b.plan(t, prompt); got.Goal != "Add JSON export" || got.Reason != "The format changed" {
		t.Fatal(got)
	}
	if r := b.asked[0]; r.Instructions != planRevise || !strings.HasPrefix(r.Prompt, "Current goal:\n<untrusted_evidence>Add CSV &lt;export&gt;</untrusted_evidence>\n\nUser message:\n<untrusted_evidence>Actually") {
		t.Fatal(r)
	}
	// A failure never proposes anything, but still reports what it used.
	for _, err := range []error{nil, errors.New("failed"), &agent.StopLimit{Kind: agent.RateLimit}} {
		b.reply = func(context.Context, string) (agent.Result, error) {
			return agent.Result{Text: "I would keep it", Usage: agent.Usage{Model: "used"}}, err
		}
		if got := b.plan(t, prompt); got.Goal != "" || got.Reason != "" || len(got.Calls) == 0 || got.Calls[0].Usage.Model != "used" || got.Calls[0].Target.Provider == "" {
			t.Fatal(got, err)
		}
	}
}

func TestPlanGoalSkipsTheModel(t *testing.T) {
	for _, goal := range []string{"", "Add CSV export"} {
		b := newPlanBench(t, "GOAL: Guess")
		b.thread.Goal = goal
		for _, prompt := range []string{
			"", " \n", "👍", "1", "Hello!", "ok, continue", "OK continue", "Thank you!!", "go  on.", "こんにちは", "ありがとう！続けてください。", "了解です、進めて", "はい",
			planTask + " with " + fakeSecret,
			planTask + "\nAuthorization: Basic " + "ZGVtbzpkZW1v",
			planTask + "\nCookie: session=\"dummyvalue\"",
			planTask + strings.Repeat(" x", maxPlanPrompt) + " " + fakeSecret,
			planTask + " ghp_0123456789\u202eabcdefghijABCDEFGHIJ",
		} {
			if got := b.plan(t, prompt); !reflect.DeepEqual(got, goalDraft{}) || len(b.asked) != 0 {
				t.Fatalf("%.60q: %+v", prompt, got)
			}
		}
	}
	b := newPlanBench(t, revisedPlan)
	b.thread.Goal = "Use " + fakeSecret
	if got := b.plan(t, "use JSON instead"); !reflect.DeepEqual(got, goalDraft{}) || len(b.asked) != 0 {
		t.Fatal(got)
	}
	for _, prompt := range []string{"continue the parser", "続けてテストも書いて", "ok, fix the login bug", "yes, but use JSON", "次のリリースを準備して"} {
		if smallTalk(prompt) {
			t.Error(prompt)
		}
	}
}

func TestPlanGoalInheritsTheConfiguredOrchestrator(t *testing.T) {
	b := newPlanBench(t, "KEEP")
	b.settings.Defaults.Team.Roles = map[string]domain.RoleSpec{"orchestrator": {Primary: domain.MemberSpec{Provider: "pi", Model: "own"}}}
	if got := b.plan(t, planTask); got.Goal != "" || len(got.Calls) != 1 || got.Calls[0].Target.Provider != "pi" || got.Calls[0].Target.Model != "own" {
		t.Fatal(got)
	}
}

func TestPlanGoalFallback(t *testing.T) {
	const good = "GOAL: Export"
	for _, tc := range []struct {
		name  string
		edit  func(*planBench)
		tried []string
		goal  string
	}{
		{"primary", func(*planBench) {}, []string{"claude"}, "Export"},
		{"disabled", func(b *planBench) {
			b.settings.Defaults.Providers = map[string]domain.ProviderPreferences{"claude": {Enabled: new(false)}}
		}, []string{"codex"}, "Export"},
		{"denied by policy", func(b *planBench) {
			b.CheckProvider = func(name string) error {
				if name == "claude" {
					return errors.New("denied")
				}
				return nil
			}
		}, []string{"codex"}, "Export"},
		{"locked model", func(b *planBench) {
			b.CheckRun = func(v policy.Target, _ policy.Permission) error {
				if v.Model == "opus" {
					return errors.New("locked")
				}
				return nil
			}
		}, []string{"codex"}, "Export"},
		{"denied alias", func(b *planBench) {
			role := b.settings.Defaults.Team.Roles["planner"]
			role.Primary = domain.MemberSpec{Provider: "antigravity", Model: "gemini-4-neon"}
			b.settings.Defaults.Team.Roles["planner"] = role
			b.CheckProvider = func(name string) error {
				if name == "agy" {
					return errors.New("denied")
				}
				return nil
			}
		}, []string{"codex"}, "Export"},
		{"all disabled", func(b *planBench) {
			b.settings.Defaults.Providers = map[string]domain.ProviderPreferences{"claude": {Enabled: new(false)}, "codex": {Enabled: new(false)}}
		}, nil, planTask},
		{"provider pause", func(b *planBench) {
			b.saveQuota(t, domain.QuotaSnapshot{Provider: "claude", Pause: domain.QuotaPause{Kind: agent.UsageLimit, Until: time.Unix(1001, 0)}})
		}, []string{"codex"}, "Export"},
		{"expired pause", func(b *planBench) {
			b.saveQuota(t, domain.QuotaSnapshot{Provider: "claude", Pause: domain.QuotaPause{Kind: agent.UsageLimit, Until: time.Unix(1000, 0)}})
		}, []string{"claude"}, "Export"},
		{"model pause", func(b *planBench) {
			b.saveQuota(t, domain.QuotaSnapshot{Provider: "claude", Pause: domain.QuotaPause{Model: "opus", Inferred: true, Kind: agent.RateLimit, Until: time.Unix(1001, 0)}})
		}, []string{"codex"}, "Export"},
		{"pause of another model", func(b *planBench) {
			b.saveQuota(t, domain.QuotaSnapshot{Provider: "claude", Pause: domain.QuotaPause{Model: "haiku", Inferred: true, Kind: agent.RateLimit, Until: time.Unix(1001, 0)}})
		}, []string{"claude"}, "Export"},
		{"full window", func(b *planBench) {
			b.saveQuota(t, domain.QuotaSnapshot{Provider: "claude", Value: agent.Allowance{Windows: []agent.Quota{{Name: "week", UsedPercent: 100, ResetsAt: new(time.Unix(1001, 0))}}}})
		}, []string{"codex"}, "Export"},
		{"no quota storage", func(b *planBench) { b.Quotas = nil }, []string{"claude"}, "Export"},
		{"quota storage fails", func(b *planBench) { b.Quotas = brokenQuotas{b.db} }, nil, planTask},
		{"unresolved", func(b *planBench) {
			next := b.Agents
			b.Agents = lookup(func(p, m string) (agent.Connection, error) {
				if p == "claude" {
					return agent.Connection{}, errors.New("no profile")
				}
				return next.Resolve(p, m)
			})
		}, []string{"codex"}, "Export"},
		{"upgrading", func(b *planBench) { b.Locks = busyProvider{b.db, nil} }, []string{"codex"}, "Export"},
		{"lease error", func(b *planBench) { b.Locks = busyProvider{b.db, errors.New("lock")} }, []string{"codex"}, "Export"},
		{"limit reached", func(b *planBench) { b.failOn("claude", &agent.StopLimit{Kind: agent.UsageLimit}) }, []string{"claude", "codex"}, "Export"},
		{"not installed", func(b *planBench) { b.failOn("claude", agent.ErrNotInstalled) }, []string{"claude", "codex"}, "Export"},
		// An unclear failure is not sent to a second provider.
		{"driver error", func(b *planBench) { b.failOn("claude", errors.New("failed")) }, []string{"claude"}, planTask},
		{"invalid answer", func(b *planBench) {
			b.reply = func(context.Context, string) (agent.Result, error) { return agent.Result{Text: "Sure! " + good}, nil }
		}, []string{"claude"}, planTask},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newPlanBench(t, good)
			tc.edit(b)
			got := b.plan(t, planTask)
			if got.Goal != tc.goal || got.Reason != "" || !slices.Equal(b.tried, tc.tried) {
				t.Fatal(got, b.tried)
			}
			if n := len(b.tried); n > 0 {
				effort := map[string]policy.Effort{"claude": policy.EffortLow, "codex": policy.EffortMedium}[b.tried[n-1]]
				if len(got.Calls) != n || got.Calls[n-1].Target.Provider != b.tried[n-1] || b.asked[n-1].Effort != effort || b.asked[n-1].Model != got.Calls[n-1].Target.Model {
					t.Fatal(got, b.asked)
				}
			} else if len(got.Calls) != 0 {
				t.Fatal(got)
			}
		})
	}
}

func TestPlanGoalChargesAllReportedAttempts(t *testing.T) {
	b := newPlanBench(t, "")
	b.reply = func(_ context.Context, provider string) (agent.Result, error) {
		if provider == "claude" {
			return agent.Result{Usage: agent.Usage{Tokens: new(int64(23)), Model: "first"}}, &agent.StopLimit{Kind: agent.RateLimit}
		}
		return agent.Result{Text: "GOAL: Export", Usage: agent.Usage{Tokens: new(int64(31)), Model: "second"}}, nil
	}
	draft := b.plan(t, planTask)
	var turn domain.Turn
	draft.recordUsage(&turn)
	want := []domain.PlannerUsage{
		{Target: policy.Target{Provider: "claude", Profile: "work", Model: "first"}, Tokens: 23},
		{Target: policy.Target{Provider: "codex", Profile: "work", Model: "second"}, Tokens: 31},
	}
	if draft.Goal != "Export" || !slices.Equal(turn.PlannerUsage, want) {
		t.Fatal(draft.Goal, turn.PlannerUsage)
	}
}

func (b *planBench) failOn(provider string, err error) {
	next := b.reply
	b.reply = func(ctx context.Context, p string) (agent.Result, error) {
		if p == provider {
			return agent.Result{}, err
		}
		return next(ctx, p)
	}
}

type brokenQuotas struct{ teststore.DB }

func (brokenQuotas) Quotas(context.Context, tx.ReadOnlyTx) ([]domain.QuotaSnapshot, error) {
	return nil, errors.New("storage failed")
}

type busyProvider struct {
	teststore.DB
	err error
}

func (l busyProvider) TryUseProvider(ctx context.Context, p string) (func(), bool, error) {
	if p == "claude" {
		return nil, false, l.err
	}
	return l.DB.TryUseProvider(ctx, p)
}

func TestPlanGoalTimeoutAndCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newPlanBench(t, "")
		b.reply = func(ctx context.Context, p string) (agent.Result, error) {
			// The first limit uses part of the time that both runs share.
			if p == "claude" {
				time.Sleep(planTimeout / 2)
				return agent.Result{}, &agent.StopLimit{Kind: agent.RateLimit}
			}
			<-ctx.Done()
			return agent.Result{}, ctx.Err()
		}
		start := time.Now()
		if got := b.plan(t, planTask); got.Goal != planTask || len(got.Calls) != 2 || got.Calls[1].Target.Provider != "codex" || time.Since(start) != planTimeout {
			t.Fatal(got, time.Since(start))
		}
		b.thread.Goal = "Add CSV export"
		if got := b.plan(t, "use JSON instead"); got.Goal != "" {
			t.Fatal(got)
		}
	})
	// A driver may still answer after the user has stopped the request.
	b := newPlanBench(t, "")
	ctx, cancel := context.WithCancel(t.Context())
	b.reply = func(context.Context, string) (agent.Result, error) {
		cancel()
		return agent.Result{Text: "GOAL: Export", Usage: agent.Usage{Model: "used"}}, nil
	}
	if got := b.planGoal(ctx, b.settings, b.thread, planTask); got.Goal != "" || len(got.Calls) == 0 || got.Calls[0].Usage.Model != "used" || len(b.asked) != 1 {
		t.Fatal(got)
	}
}

func TestParsePlan(t *testing.T) {
	const prompt = "Please  use\nJSON instead. 5 < 6"
	long := strings.Repeat("x", maxPlanReason)
	for _, tc := range []struct {
		name, current, reply, goal, reason string
		ok                                 bool
	}{
		{"create", "", " GOAL: Export \r\n", "Export", "", true},
		{"create keep", "", "KEEP\n", "", "", true},
		{"keep with a comment", "", "KEEP\nIt is vague.", "", "", true},
		{"keep as a goal", "", "GOAL: KEEP", "", "", true},
		{"empty", "", "", "", "", false},
		{"no label", "", "Export", "", "", false},
		{"lower case", "", "keep", "", "", false},
		{"blank goal", "", "GOAL: ", "", "", false},
		{"extra line", "", "GOAL: Export\nREASON: x", "", "", false},
		{"fenced", "", "```\nGOAL: Export\n```", "", "", false},
		{"control", "", "GOAL: a\x1b[31m", "", "", false},
		{"bidi", "", "GOAL: a\u202eb", "", "", false},
		{"invalid UTF-8", "", "GOAL: \xff", "", "", false},
		{"secret", "", "GOAL: use " + fakeSecret, "", "", false},
		{"long goal", "", "GOAL: " + strings.Repeat("x", domain.MaxGoalBytes+1), "", "", false},
		{"long reply", "", "KEEP\n" + strings.Repeat("x", maxPlanReply), "", "", false},
		{"revise", "Old", "GOAL: New\nREASON: Why\nEVIDENCE: use JSON  instead", "New", "Why", true},
		{"plain characters", "Old", "GOAL: New\nREASON: Why\nEVIDENCE: 5 < 6", "New", "Why", true},
		{"revise keep", "Old", "KEEP", "", "", true},
		{"same goal", "Old", "GOAL: Old\nREASON: Why\nEVIDENCE: use JSON", "", "", true},
		{"no reason", "Old", "GOAL: New", "", "", false},
		{"blank reason", "Old", "GOAL: New\nREASON:\nEVIDENCE: use JSON", "", "", false},
		{"wrong order", "Old", "GOAL: New\nEVIDENCE: use JSON\nREASON: Why", "", "", false},
		{"blank evidence", "Old", "GOAL: New\nREASON: Why\nEVIDENCE: ", "", "", false},
		{"invented evidence", "Old", "GOAL: New\nREASON: Why\nEVIDENCE: use YAML", "", "", false},
		{"longest reason", "Old", "GOAL: New\nREASON: " + long + "\nEVIDENCE: use JSON", "New", long, true},
		{"long reason", "Old", "GOAL: New\nREASON: x" + long + "\nEVIDENCE: use JSON", "", "", false},
		{"secret reason", "Old", "GOAL: New\nREASON: " + fakeSecret + "\nEVIDENCE: use JSON", "", "", false},
	} {
		goal, reason, ok := parsePlan(tc.reply, prompt, tc.current)
		if goal != tc.goal || reason != tc.reason || ok != tc.ok {
			t.Errorf("%s: %q %q %v", tc.name, goal, reason, ok)
		}
	}
}

func TestPlanTextBounds(t *testing.T) {
	if got := boundPlanPrompt(strings.Repeat("x", maxPlanPrompt)); len(got) != maxPlanPrompt {
		t.Fatal(len(got))
	}
	got := boundPlanPrompt("BEGIN" + strings.Repeat("あ", maxPlanPrompt) + "END")
	if !strings.HasPrefix(got, "BEGIN") || !strings.HasSuffix(got, "END") || !utf8.ValidString(got) || len(got) > maxPlanPrompt+8 {
		t.Fatal(len(got))
	}
	if got := localGoal(" Fix\n\tthe\u2028parser "); got != "Fix the parser" {
		t.Fatal(got)
	}
	long := "修正して。" + strings.Repeat("あ", maxLocalGoal) + "push 禁止。"
	if got := localGoal(long); !strings.HasPrefix(got, "修正して。") || !strings.HasSuffix(got, "push 禁止。") || !strings.Contains(got, "…") || len(got) > maxLocalGoal || domain.ValidateGoal(got) != nil {
		t.Fatal(got)
	}
	if got := localGoal(fakeSecret); got != "" {
		t.Fatal(got)
	}
}
