package usecase

import (
	"context"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/teststore"
)

func TestPlanLimitedAgyQuotaFamilies(t *testing.T) {
	now := time.Unix(1000, 0).UTC()
	reset := now.Add(time.Hour)
	rows3pFull := []domain.QuotaSnapshot{{
		Provider: "agy",
		Profile:  "work",
		At:       now,
		Value: agent.Allowance{Windows: []agent.Quota{
			{Name: "3p-5h", UsedPercent: 99, ResetsAt: &reset},
			{Name: "gemini-5h", UsedPercent: 1, ResetsAt: &reset},
		}},
	}}
	for _, tc := range []struct {
		model string
		want  bool
	}{
		{"gemini-4-neon", false},
		{"gemini-4-hydrogen-medium", false},
		{"claude-opus-5-6", true},
		{"gpt-6.3-astra", true},
		{"", true},
		{"unknown-family", true},
	} {
		target := policy.Target{Provider: "agy", Profile: "work", Model: tc.model}
		if got := planLimited(rows3pFull, target, now); got != tc.want {
			t.Errorf("3p-5h=99%% planLimited(agy/%q) = %v, want %v", tc.model, got, tc.want)
		}
	}

	rowsGeminiFull := []domain.QuotaSnapshot{{
		Provider: "agy",
		Profile:  "work",
		At:       now,
		Value: agent.Allowance{Windows: []agent.Quota{
			{Name: "gemini-weekly", UsedPercent: 100, ResetsAt: &reset},
			{Name: "3p-weekly", UsedPercent: 5, ResetsAt: &reset},
		}},
	}}
	for _, tc := range []struct {
		model string
		want  bool
	}{
		{"gemini-4-neon", true},
		{"claude-opus-5-6", false},
		{"gpt-6-luna", false},
		{"", true},
		{"custom-model", true},
	} {
		target := policy.Target{Provider: "agy", Profile: "work", Model: tc.model}
		if got := planLimited(rowsGeminiFull, target, now); got != tc.want {
			t.Errorf("gemini-weekly=100%% planLimited(agy/%q) = %v, want %v", tc.model, got, tc.want)
		}
	}

	// Account-wide stop blocks every agy model regardless of family.
	rowsAccountStop := []domain.QuotaSnapshot{{
		Provider: "agy",
		Profile:  "work",
		At:       now,
		Pause:    domain.QuotaPause{Kind: agent.UsageLimit, Until: reset},
	}}
	for _, model := range []string{"gemini-4-neon", "claude-opus-5-6", ""} {
		if !planLimited(rowsAccountStop, policy.Target{Provider: "agy", Profile: "work", Model: model}, now) {
			t.Errorf("account stop did not block agy/%q", model)
		}
	}

	// Non-agy providers keep blocking regardless of window name.
	rowsCodex := []domain.QuotaSnapshot{{
		Provider: "codex",
		Profile:  "work",
		At:       now,
		Value:    agent.Allowance{Windows: []agent.Quota{{Name: "3p-5h", UsedPercent: 99, ResetsAt: &reset}}},
	}}
	if !planLimited(rowsCodex, policy.Target{Provider: "codex", Profile: "work", Model: "gemini-4-neon"}, now) {
		t.Error("non-agy provider must not scope windows by agy family")
	}
}

func TestCheckChildQuotaAgyFamilies(t *testing.T) {
	ctx := t.Context()
	db := teststore.New(t).Open(t)
	now := time.Unix(1000, 0).UTC()
	reset := now.Add(time.Hour)
	s := &Service{
		Tx: db, Locks: db, Threads: db, Conversation: db, Sessions: db,
		Receipts: db, Outbox: db, Queues: db, Memories: db, Quotas: db,
		Now: func() time.Time { return now },
	}
	if err := db.RunWritable(ctx, func(w tx.WritableTx) error {
		if err := db.SaveThread(ctx, w, domain.Thread{ID: "parent-thread", Project: "/repo"}); err != nil {
			return err
		}
		if err := db.SaveTurn(ctx, w, domain.Turn{
			Key:    "parent-key",
			At:     policy.Anchor{Thread: "parent-thread", Tools: policy.Tools{AutoDelegate: true}},
			Status: domain.Running,
		}); err != nil {
			return err
		}
		return db.SaveQuota(ctx, w, domain.QuotaSnapshot{
			Provider: "agy",
			Profile:  "work",
			At:       now,
			Value: agent.Allowance{Windows: []agent.Quota{
				{Name: "3p-5h", UsedPercent: 99, ResetsAt: &reset},
				{Name: "gemini-5h", UsedPercent: 1, ResetsAt: &reset},
			}},
		})
	}); err != nil {
		t.Fatal(err)
	}

	origin := domain.Effect{Thread: "parent-thread", Key: "parent-key"}
	for _, tc := range []struct {
		model   string
		blocked bool
	}{
		{"gemini-4-neon", false},
		{"claude-opus-5-6", true},
		{"gpt-6.3-astra", true},
		{"", true},
		{"unknown-family", true},
	} {
		var err error
		if txErr := db.RunReadOnly(ctx, func(r tx.ReadOnlyTx) error {
			err = s.checkChildQuota(ctx, r, origin, policy.Target{Provider: "agy", Profile: "work", Model: tc.model})
			return nil
		}); txErr != nil {
			t.Fatal(txErr)
		}
		if (err != nil) != tc.blocked {
			t.Errorf("checkChildQuota(agy/%q) err=%v, want blocked=%v", tc.model, err, tc.blocked)
		}
	}
}

func TestCheckChildQuotaUsesNewestTurnOrSnapshot(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(2000, 0).UTC()
	reset := now.Add(time.Hour)
	origin := domain.Effect{Thread: "parent-thread", Key: "parent-key"}

	setup := func(t *testing.T) (*Service, teststore.DB) {
		t.Helper()
		db := teststore.New(t).Open(t)
		s := &Service{
			Tx: db, Locks: db, Threads: db, Conversation: db, Sessions: db,
			Receipts: db, Outbox: db, Queues: db, Memories: db, Quotas: db,
			Now: func() time.Time { return now },
		}
		if err := db.RunWritable(ctx, func(w tx.WritableTx) error {
			if err := db.SaveThread(ctx, w, domain.Thread{ID: "parent-thread", Project: "/repo"}); err != nil {
				return err
			}
			return db.SaveTurn(ctx, w, domain.Turn{
				Key:    "parent-key",
				At:     policy.Anchor{Thread: "parent-thread", Tools: policy.Tools{AutoDelegate: true}},
				Status: domain.Running,
			})
		}); err != nil {
			t.Fatal(err)
		}
		return s, db
	}

	check := func(t *testing.T, s *Service, db teststore.DB, target policy.Target) error {
		t.Helper()
		var got error
		if err := db.RunReadOnly(ctx, func(r tx.ReadOnlyTx) error {
			got = s.checkChildQuota(ctx, r, origin, target)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return got
	}

	t.Run("turn newer than account snapshot blocks child", func(t *testing.T) {
		s, db := setup(t)
		if err := db.RunWritable(ctx, func(w tx.WritableTx) error {
			if err := db.SaveQuota(ctx, w, domain.QuotaSnapshot{
				Provider: "claude", Profile: "work", At: now.Add(-10 * time.Minute),
				Value: agent.Allowance{Windows: []agent.Quota{{Name: "5h", UsedPercent: 10, ResetsAt: &reset}}},
			}); err != nil {
				return err
			}
			return db.SaveTurn(ctx, w, domain.Turn{
				Key:    "done-1",
				At:     policy.Anchor{Thread: "parent-thread", Target: policy.Target{Provider: "claude", Profile: "work", Model: "claude-opus-5-6"}},
				Status: domain.Completed,
				Ended:  now.Add(-time.Minute),
				Reply:  agent.Result{Usage: agent.Usage{Limits: []agent.Quota{{Name: "5h", UsedPercent: 99, ResetsAt: &reset}}}},
			})
		}); err != nil {
			t.Fatal(err)
		}
		if err := check(t, s, db, policy.Target{Provider: "claude", Profile: "work", Model: "claude-opus-5-6"}); err == nil {
			t.Fatal("expected child to be blocked by newer completed turn reporting 99% usage")
		}
	})

	t.Run("account snapshot newer than turn unblocks child", func(t *testing.T) {
		s, db := setup(t)
		if err := db.RunWritable(ctx, func(w tx.WritableTx) error {
			if err := db.SaveTurn(ctx, w, domain.Turn{
				Key:    "done-1",
				At:     policy.Anchor{Thread: "parent-thread", Target: policy.Target{Provider: "claude", Profile: "work", Model: "claude-opus-5-6"}},
				Status: domain.Completed,
				Ended:  now.Add(-10 * time.Minute),
				Reply:  agent.Result{Usage: agent.Usage{Limits: []agent.Quota{{Name: "5h", UsedPercent: 99, ResetsAt: &reset}}}},
			}); err != nil {
				return err
			}
			return db.SaveQuota(ctx, w, domain.QuotaSnapshot{
				Provider: "claude", Profile: "work", At: now.Add(-time.Minute),
				Value: agent.Allowance{Windows: []agent.Quota{{Name: "5h", UsedPercent: 12, ResetsAt: &reset}}},
			})
		}); err != nil {
			t.Fatal(err)
		}
		if err := check(t, s, db, policy.Target{Provider: "claude", Profile: "work", Model: "claude-opus-5-6"}); err != nil {
			t.Fatalf("expected newer account snapshot to unblock child, got %v", err)
		}
	})

	t.Run("turn without quota storage still blocks child", func(t *testing.T) {
		s, db := setup(t)
		s.Quotas = nil
		if err := db.RunWritable(ctx, func(w tx.WritableTx) error {
			return db.SaveTurn(ctx, w, domain.Turn{
				Key:    "done-1",
				At:     policy.Anchor{Thread: "parent-thread", Target: policy.Target{Provider: "codex", Profile: "work", Model: "gpt-6.3-astra"}},
				Status: domain.Completed,
				Ended:  now.Add(-time.Minute),
				Reply:  agent.Result{Usage: agent.Usage{Limits: []agent.Quota{{Name: "5h", UsedPercent: 99, ResetsAt: &reset}}}},
			})
		}); err != nil {
			t.Fatal(err)
		}
		if err := check(t, s, db, policy.Target{Provider: "codex", Profile: "work", Model: "gpt-6.3-astra"}); err == nil {
			t.Fatal("expected completed turn 99% usage to block child even without quota storage")
		}
	})
}

// Sanity-check full delegation flow with turn-reported saturation.
func TestDelegatedChildBlockedAfterTurnReportsSaturation(t *testing.T) {
	ctx := t.Context()
	db := teststore.New(t).Open(t)
	now := time.Unix(3000, 0).UTC()
	reset := now.Add(time.Hour)
	var childCalls int
	var s *Service
	driver := planDriver(func(ctx context.Context, req agent.Request, _ agent.Hooks) (agent.Result, error) {
		if req.Key != "parent" {
			childCalls++
			return agent.Result{Text: "child ok"}, nil
		}
		child, err := (*req.Delegate)(ctx, agent.ToolInput{Target: "claude/claude-opus-5-6", Task: "do work"})
		if err != nil {
			return agent.Result{}, err
		}
		if child.Status != "failed" || child.Limit != agent.UsageLimit {
			t.Errorf("child = %+v, want failed with usage_limit", child)
		}
		return agent.Result{Text: "done"}, nil
	})
	s = &Service{
		Tx: db, Locks: db, Threads: db, Conversation: db, Sessions: db,
		Receipts: db, Outbox: db, Queues: db, Memories: db, Quotas: db,
		Now: func() time.Time { return now },
		Agents: lookup(func(p, m string) (agent.Connection, error) {
			return agent.Connection{Target: policy.Target{Provider: p, Model: m, Profile: "work"}, Driver: driver}, nil
		}),
	}
	if err := db.RunWritable(ctx, func(w tx.WritableTx) error {
		if err := db.SaveThread(ctx, w, domain.Thread{ID: "earlier", Project: "/repo"}); err != nil {
			return err
		}
		return db.SaveTurn(ctx, w, domain.Turn{
			Key:    "k-earlier",
			At:     policy.Anchor{Thread: "earlier", Target: policy.Target{Provider: "claude", Profile: "work", Model: "claude-opus-5-6"}},
			Status: domain.Completed,
			Ended:  now.Add(-time.Minute),
			Reply:  agent.Result{Usage: agent.Usage{Limits: []agent.Quota{{Name: "5h", UsedPercent: 99, ResetsAt: &reset}}}},
		})
	}); err != nil {
		t.Fatal(err)
	}
	_, err := s.Send(ctx, Submit{
		Key:             "parent",
		Project:         "/repo",
		Provider:        "codex",
		Model:           "gpt-6.3-astra",
		Text:            "delegate",
		Delegate:        true,
		AutoDelegate:    true,
		DelegateTargets: "claude/claude-opus-5-6",
	}, agent.Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	if childCalls != 0 {
		t.Fatalf("saturated child ran %d times", childCalls)
	}
}

func TestObservationBlockedForAndFamilyRecovery(t *testing.T) {
	now := time.Unix(4000, 0).UTC()
	reset := now.Add(30 * time.Minute)
	// ActiveStop with explicit window reset propagates resetAt.
	stopObs := Observation{
		Target: policy.Target{Provider: "agy"},
		Ended:  now.Add(-time.Minute),
		Usage:  agent.Usage{Limit: &agent.StopLimit{Kind: agent.UsageLimit, Windows: []agent.LimitWindow{{Name: "5h", ResetsAt: &reset}}}},
	}
	if kind, until, blocked := stopObs.BlockedFor("gemini-4-neon", now); !blocked || kind != agent.UsageLimit || !until.Equal(reset) {
		t.Fatalf("stopObs.BlockedFor = (%q, %v, %v)", kind, until, blocked)
	}
	// Expired pause is ignored; matching family measurement reopens inferred pause.
	v := Observation{
		Target:   policy.Target{Provider: "agy"},
		LimitsAt: now,
		Usage: agent.Usage{Limits: []agent.Quota{
			{Name: "gemini-5h", UsedPercent: 10, ResetsAt: &reset},
			{Name: "3p-5h", UsedPercent: 99, ResetsAt: &reset},
		}},
		Pauses: []domain.QuotaPause{{Model: "gemini-4-neon", Kind: agent.RateLimit, Until: now.Add(-time.Second), Inferred: true}},
	}
	if _, _, blocked := v.BlockedFor("gemini-4-neon", now); blocked {
		t.Fatal("expired pause and 3p-5h must not block gemini-4-neon")
	}
	v.includePause(domain.QuotaSnapshot{
		Provider: "agy", At: now.Add(-time.Minute),
		Pause: domain.QuotaPause{Model: "gemini-4-neon", Kind: agent.UsageLimit, Until: reset, Inferred: true},
	}, now)
	if len(v.Pauses) != 1 {
		t.Fatalf("newer gemini-5h=10%% should reopen gemini pause, pauses=%+v", v.Pauses)
	}
	// A 3p-only measurement does not reopen a gemini pause.
	vOnly3p := Observation{
		Target:   policy.Target{Provider: "agy"},
		LimitsAt: now,
		Usage:    agent.Usage{Limits: []agent.Quota{{Name: "3p-5h", UsedPercent: 10, ResetsAt: &reset}}},
	}
	vOnly3p.includePause(domain.QuotaSnapshot{
		Provider: "agy", At: now.Add(-time.Minute),
		Pause: domain.QuotaPause{Model: "gemini-4-neon", Kind: agent.UsageLimit, Until: reset, Inferred: true},
	}, now)
	if len(vOnly3p.Pauses) != 1 {
		t.Fatalf("3p-only measurement must not reopen gemini pause: %+v", vOnly3p.Pauses)
	}
}
