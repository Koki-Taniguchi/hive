package usecase

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

func usageTurn(key string, seconds int64, windows ...agent.Quota) domain.Turn {
	target := policy.Target{Provider: "codex", Profile: "work", Model: "chosen"}
	return domain.Turn{Key: key, At: policy.Anchor{Thread: "thread", Target: target}, Status: domain.Completed,
		Ended: time.Unix(seconds, 0), Reply: agent.Result{Usage: agent.Usage{Limits: windows, Tokens: &seconds}}}
}

func TestUsageOrderDoesNotMixTheLastTurnWithTheLastQuota(t *testing.T) {
	earlier := usageTurn("early", 3, agent.Quota{Name: "day", UsedPercent: 21})
	middle := usageTurn("middle", 5, agent.Quota{Name: "week", UsedPercent: 72})
	last := usageTurn("last", 7)
	turns := []domain.Turn{earlier, middle, last}
	for _, order := range [][3]int{{0, 1, 2}, {1, 0, 2}, {0, 2, 1}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}} {
		got := make(observations)
		for _, i := range order {
			got.recordTurn(turns[i])
		}
		row := got[profile{"codex", "work"}]
		if row.Key != "last" || row.Ended.Unix() != 7 || row.Usage.Tokens == nil || *row.Usage.Tokens != 7 || row.LimitsAt.Unix() != 5 || row.Source != "turn" || !slices.Equal(row.Usage.Limits, middle.Reply.Usage.Limits) {
			t.Fatal(order, row)
		}
	}
}

func TestAccountCanReportEitherFieldWithoutReplacingTheModelOrWindows(t *testing.T) {
	for mask := range 8 {
		m := make(observations)
		turn := usageTurn("turn", 10, agent.Quota{Name: "turn"})
		m.recordTurn(turn)
		q := domain.QuotaSnapshot{Provider: "codex", Profile: "work", At: time.Unix(11, 0)}
		if mask&1 != 0 {
			q.Value.Windows = []agent.Quota{{Name: "new"}}
		}
		if mask&2 != 0 {
			q.Value.Allowed = new(false)
		}
		if mask&4 != 0 {
			q.Value.Resets = new(int64(0))
		}
		m.recordQuota(q, true)
		row := m[profile{"codex", "work"}]
		if row.Target != turn.At.Target || row.Key != "turn" || row.Thread != "thread" || row.Status != domain.Completed {
			t.Fatal(mask, row)
		}
		if mask&1 == 0 {
			if row.Source != "turn" || row.LimitsAt != turn.Ended || !slices.Equal(row.Usage.Limits, turn.Reply.Usage.Limits) {
				t.Fatal(mask, row)
			}
		} else if row.Source != "account" || row.LimitsAt != q.At || !slices.Equal(row.Usage.Limits, q.Value.Windows) {
			t.Fatal(mask, row)
		}
		var at time.Time
		if mask&6 != 0 {
			at = q.At
		}
		if row.AccountAt != at || !reflect.DeepEqual(row.Allowed, q.Value.Allowed) || !reflect.DeepEqual(row.Resets, q.Value.Resets) {
			t.Fatal(mask, row)
		}
	}
}

func TestProfileFilterKeepsLatestModelAndDoesNotPolluteTheCache(t *testing.T) {
	m := make(observations)
	m.recordTurn(usageTurn("seen", 7))
	if row := m[profile{"codex", "work"}]; row.Source != "" || !row.LimitsAt.IsZero() {
		t.Fatal(row)
	}
	for _, key := range []profile{{"pi", "local"}, {"codex", "home"}, {"claude", "other"}} {
		q := domain.QuotaSnapshot{Provider: key.provider, Profile: key.identity, At: time.Unix(1, 0), Value: agent.Allowance{Allowed: new(true)}}
		m.recordQuota(q, true)
		if _, ok := m[key]; ok {
			t.Fatal("unrelated profile in thread scope", key)
		}
		m.recordQuota(q, false)
	}
	got := m.rows(map[profile]string{{"codex", "work"}: "updated", {"agy", "new"}: "no_data"})
	if len(got) != 2 || got[0].Check != "no_data" || got[0].Target != (policy.Target{Provider: "agy", Profile: "new"}) || got[1].Key != "seen" || got[1].Target.Model != "chosen" || got[1].Check != "updated" {
		t.Fatal(got)
	}
	var order []string
	for _, row := range m.rows(nil) {
		if row.Check != "" {
			t.Fatal(row)
		}
		order = append(order, row.Target.Provider+"/"+row.Target.Profile)
	}
	if !slices.Equal(order, []string{"claude/other", "codex/home", "codex/work", "pi/local"}) {
		t.Fatal(order)
	}
	a, b := Observation{Target: policy.Target{Provider: "codex", Profile: "x"}}, Observation{Target: policy.Target{Provider: "codex", Profile: "y"}}
	if compareObservations(a, b) >= 0 || compareObservations(b, a) <= 0 || compareObservations(a, a) != 0 {
		t.Fatal("profiles must sort by identity")
	}
}
