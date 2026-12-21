package domain

import (
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

func TestQuotaStorageSeparatesMeasurementsStopsAndReports(t *testing.T) {
	now := time.Unix(42, 0).UTC()
	account := QuotaSnapshot{Provider: "agy", Profile: "test", At: now, Value: agent.Allowance{Allowed: new(true)}}
	seen := map[string]bool{}
	for _, p := range []QuotaPause{
		{}, {Kind: agent.UsageLimit}, {Kind: agent.RateLimit}, {Kind: agent.SpendLimit},
		{Kind: agent.UsageLimit, Inferred: true}, {Kind: agent.UsageLimit, Inferred: true, Model: "model-1"}, {Kind: agent.UsageLimit, Inferred: true, Model: "model-2"},
	} {
		x := account
		if p.Kind != "" {
			p.Until = now.Add(time.Hour)
			x.Pause = p
			x.Value = agent.Allowance{}
		}
		if !x.Valid() || seen[x.StorageKey()] {
			t.Fatal("invalid or overlapping record", x)
		}
		seen[x.StorageKey()] = true
	}
	if account.StorageKey() != "agy\x00test" {
		t.Fatal("legacy account key changed")
	}
	for _, p := range []QuotaPause{
		{Kind: agent.SessionBudget, Until: now},
		{Kind: agent.SpendLimit, Until: now, Inferred: true},
		{Kind: agent.RateLimit, Until: now, Model: "invalid\x00name", Inferred: true},
		{Kind: agent.RateLimit, Until: now, Model: "wrong-scope"},
		{Kind: agent.UsageLimit},
	} {
		x := account
		x.Pause = p
		x.Value = agent.Allowance{}
		if x.Valid() {
			t.Fatal("invalid record", x)
		}
	}
	account.Pause = QuotaPause{Kind: agent.RateLimit, Until: now}
	if account.Valid() {
		t.Fatal("mixed observation and pause")
	}
}
