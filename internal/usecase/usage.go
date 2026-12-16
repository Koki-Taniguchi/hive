package usecase

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"hive/internal/agent"
	"hive/internal/domain"
	"hive/internal/domain/tx"
	"hive/internal/policy"
)

// Observation is the last finished turn per provider profile in scope.
// Never add together counters from different windows or native sessions.
type Observation struct {
	Target   policy.Target `json:"target"`
	Thread   string        `json:"thread"`
	Key      string        `json:"key"`
	Ended    time.Time     `json:"ended"`
	LimitsAt time.Time     `json:"limits_at,omitzero"`
	Status   domain.Status `json:"status"`
	Usage    agent.Usage   `json:"usage"`
}

func (s *Service) Usage(ctx context.Context, id string) ([]Observation, error) {
	type profile struct{ provider, identity string }
	latest := make(map[profile]Observation)
	err := s.Tx.RunReadOnly(ctx, func(r tx.ReadOnlyTx) error {
		threads, err := s.Threads.Threads(ctx, r)
		if err != nil {
			return err
		}
		found := id == ""
		for _, thread := range threads {
			if id != "" && thread.ID != id {
				continue
			}
			found = true
			turns, err := s.Conversation.History(ctx, r, thread.ID)
			if err != nil {
				return err
			}
			for _, x := range turns {
				if x.Status == domain.Running {
					continue
				}
				k := profile{x.At.Target.Provider, x.At.Target.Profile}
				old, ok := latest[k]
				// A turn without a quota event does not mean the account
				// regained its entire allowance. Preserve the observation time.
				limits, at := old.Usage.Limits, old.LimitsAt
				if len(x.Reply.Usage.Limits) > 0 && !x.Ended.Before(at) {
					limits, at = x.Reply.Usage.Limits, x.Ended
				}
				if !ok || !x.Ended.Before(old.Ended) {
					old = Observation{Target: x.At.Target, Thread: x.At.Thread, Key: x.Key, Ended: x.Ended, Status: x.Status, Usage: x.Reply.Usage}
				}
				old.Usage.Limits, old.LimitsAt = limits, at
				latest[k] = old
			}
		}
		if !found {
			return domain.ErrMissing
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := slices.Collect(maps.Values(latest))
	slices.SortFunc(out, func(a, b Observation) int {
		if c := strings.Compare(a.Target.Provider, b.Target.Provider); c != 0 {
			return c
		}
		return strings.Compare(a.Target.Profile, b.Target.Profile)
	})
	return out, nil
}
