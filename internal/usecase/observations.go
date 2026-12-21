package usecase

import (
	"maps"
	"slices"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

type profile struct{ provider, identity string }

// Turn usage and the latest non-empty quota windows have separate clocks.
// visitUsage supplies turns first, then one account snapshot per profile.
type observations map[profile]Observation

func (latest observations) recordTurn(x domain.Turn) {
	k := profile{x.At.Target.Provider, x.At.Target.Profile}
	old, ok := latest[k]
	// An absent quota event cannot reset a prior observation.
	limits, at := old.Usage.Limits, old.LimitsAt
	if len(x.Reply.Usage.Limits) > 0 && !x.Ended.Before(at) {
		limits, at = x.Reply.Usage.Limits, x.Ended
	}
	if !ok || !x.Ended.Before(old.Ended) {
		old = Observation{Target: x.At.Target, Thread: x.At.Thread, Key: x.Key, Ended: x.Ended, Status: x.Status, Usage: x.Reply.Usage}
	}
	old.Usage.Limits, old.LimitsAt = limits, at
	if len(limits) > 0 {
		old.Source = "turn"
	}
	latest[k] = old
}

func (latest observations) recordQuota(x domain.QuotaSnapshot, scoped bool) {
	k := profile{x.Provider, x.Profile}
	old, exists := latest[k]
	if !exists && scoped {
		return
	}
	if !exists {
		old.Target = policy.Target{Provider: x.Provider, Profile: x.Profile}
	}
	if len(x.Value.Windows) > 0 && !x.At.Before(old.LimitsAt) {
		old.Usage.Limits, old.LimitsAt = x.Value.Windows, x.At
		old.Source = "account"
	}
	if x.Value.Allowed != nil || x.Value.Resets != nil {
		old.Allowed, old.Resets, old.AccountAt = x.Value.Allowed, x.Value.Resets, x.At
	}
	latest[k] = old
}

func (latest observations) rows(filter map[profile]string) []Observation {
	if filter != nil {
		selected := observations{}
		for k, state := range filter {
			v, ok := latest[k]
			if !ok {
				v.Target = policy.Target{Provider: k.provider, Profile: k.identity}
			}
			v.Check = state
			selected[k] = v
		}
		latest = selected
	}
	out := slices.Collect(maps.Values(latest))
	for i := range out {
		out[i].orderPauses()
	}
	slices.SortFunc(out, compareObservations)
	return out
}

func compareObservations(a, b Observation) int {
	if c := strings.Compare(a.Target.Provider, b.Target.Provider); c != 0 {
		return c
	}
	return strings.Compare(a.Target.Profile, b.Target.Profile)
}
