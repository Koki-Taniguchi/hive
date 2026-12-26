package usecase

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/meter"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

// Observation is the last finished turn per provider profile in scope.
// Never add together counters from different windows or native sessions.
type Observation struct {
	Target    policy.Target       `json:"target"`
	Thread    string              `json:"thread,omitempty"`
	Key       string              `json:"key,omitempty"`
	Ended     time.Time           `json:"ended,omitzero"`
	LimitsAt  time.Time           `json:"limits_at,omitzero"`
	Status    domain.Status       `json:"status,omitempty"`
	Source    string              `json:"limits_source,omitempty"`
	Check     string              `json:"refresh,omitempty"`
	AccountAt time.Time           `json:"account_at,omitzero"`
	Allowed   *bool               `json:"allowed,omitempty"`
	Resets    *int64              `json:"available_resets,omitempty"`
	Usage     agent.Usage         `json:"usage"`
	Pauses    []domain.QuotaPause `json:"pauses,omitempty"`
}

func (s *Service) visitUsage(ctx context.Context, id string, visit func(domain.Thread, domain.Turn), quota func(domain.QuotaSnapshot)) error {
	return s.Tx.RunReadOnly(ctx, func(r tx.ReadOnlyTx) error {
		return s.visitUsageTx(ctx, r, id, visit, quota)
	})
}

func (s *Service) visitUsageTx(ctx context.Context, r tx.ReadOnlyTx, id string, visit func(domain.Thread, domain.Turn), quota func(domain.QuotaSnapshot)) error {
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
			if x.Status == domain.Running || x.Route == policy.Imported {
				continue
			}
			visit(thread, x)
		}
	}
	if !found {
		return domain.ErrMissing
	}
	if quota != nil && s.Quotas != nil {
		data, err := s.Quotas.Quotas(ctx, r)
		if err != nil {
			return err
		}
		for _, v := range data {
			quota(v)
		}
	}
	return nil
}

// Report attributes each turn to the project recorded when it ran, so moving
// a conversation does not move its past usage. A child in a managed worktree
// keeps the project of its parent.
func (s *Service) Report(ctx context.Context, id, period, model, group string) (meter.Report, error) {
	if err := meter.ValidateGroup(group); err != nil {
		return meter.Report{}, err
	}
	if _, err := meter.Duration(period); err != nil {
		return meter.Report{}, err
	}
	if err := domain.ValidateModel(model); err != nil {
		return meter.Report{}, err
	}
	var prices meter.Prices
	var err error
	if s.Prices != nil {
		prices, err = s.Prices()
		if err != nil {
			return meter.Report{}, err
		}
	}
	var records []meter.Record
	err = s.visitUsage(ctx, id, func(thread domain.Thread, t domain.Turn) {
		record := func(target policy.Target, u agent.Usage) {
			if u.Model != "" {
				target.Model = u.Model
			}
			r := meter.Record{Provider: target.Provider, Model: target.Model, Profile: target.Profile, Ended: t.Ended, Tokens: u.Tokens, Breakdown: u.Breakdown}
			if group != "" {
				r.Project = t.At.Project
			}
			if group == "session" {
				r.Session, r.Title = thread.ID, thread.Title
			}
			records = append(records, r)
		}
		record(t.At.Target, t.Reply.Usage)
		for _, call := range t.PlannerUsage {
			if call.Target.Provider == "" {
				continue
			}
			u := agent.Usage{Tokens: &call.Tokens}
			if call.Detailed {
				u.Breakdown = &meter.Tokens{Input: call.Input, Output: call.Output, Read: call.Read, Write: call.Write}
			}
			record(call.Target, u)
		}
	}, nil)
	if err != nil {
		return meter.Report{}, err
	}
	report, err := meter.Summarize(s.Now(), period, model, prices, records)
	report.GroupBy = group
	return report, err
}

func (s *Service) Usage(ctx context.Context, id string) ([]Observation, error) {
	return s.observations(ctx, id, nil)
}

func (s *Service) observations(ctx context.Context, id string, filter map[profile]string) ([]Observation, error) {
	latest := make(observations)
	var pauses []domain.QuotaSnapshot
	err := s.visitUsage(ctx, id, func(_ domain.Thread, t domain.Turn) { latest.recordTurn(t) }, func(q domain.QuotaSnapshot) {
		if q.Pause.Kind != "" {
			pauses = append(pauses, q)
			return
		}
		latest.recordQuota(q, id != "")
	})
	if err != nil {
		return nil, err
	}
	for _, q := range pauses {
		k := profile{q.Provider, q.Profile}
		v, ok := latest[k]
		if !ok {
			continue
		}
		v.includePause(q, s.Now())
		latest[k] = v
	}
	return latest.rows(filter), nil
}

// CheckUsage selects the currently configured profile of each requested CLI.
// Only an explicit refresh contacts the CLI. A failed probe preserves the
// latest known limits and is reported separately from the measurement.
func (s *Service) CheckUsage(ctx context.Context, provider string, refresh bool) ([]Observation, error) {
	names := []string{provider}
	if provider == "" {
		names = []string{"codex", "claude", "agy", "pi"}
	}
	connections := make([]agent.Connection, len(names))
	for i, name := range names {
		c, err := s.Agents.Resolve(name, "")
		if err != nil {
			return nil, err
		}
		connections[i] = c
	}
	type probe struct {
		state string
		value domain.QuotaSnapshot
		err   error
	}
	results := make([]probe, len(connections))
	if refresh {
		if s.Quotas == nil {
			return nil, errors.New("quota storage is not configured")
		}
		at := s.Now().UTC()
		var group sync.WaitGroup
		for i, c := range connections {
			group.Go(func() {
				x := &results[i]
				x.state, x.value, x.err = s.probeLimits(ctx, c, at)
			})
		}
		group.Wait()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	filter := make(map[profile]string)
	var save []domain.QuotaSnapshot
	for i, x := range results {
		if x.err != nil {
			return nil, x.err
		}
		target := connections[i].Target
		filter[profile{target.Provider, target.Profile}] = x.state
		if x.state == "updated" {
			save = append(save, x.value)
		}
	}
	if len(save) > 0 {
		err := s.Tx.RunWritable(ctx, func(w tx.WritableTx) error {
			for _, x := range save {
				if err := s.Quotas.SaveQuota(ctx, w, x); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return s.observations(ctx, "", filter)
}

func (s *Service) probeLimits(ctx context.Context, c agent.Connection, at time.Time) (string, domain.QuotaSnapshot, error) {
	x := domain.QuotaSnapshot{Provider: c.Target.Provider, Profile: c.Target.Profile}
	if c.ReadLimits == nil {
		return "unsupported", x, nil
	}
	if s.CheckProvider != nil && s.CheckProvider(x.Provider) != nil {
		return "disabled", x, nil
	}
	unlock, ok, err := s.Locks.TryUseProvider(ctx, x.Provider)
	if err != nil {
		return "", x, err
	}
	if !ok {
		return "busy", x, nil
	}
	defer unlock()
	x.At = at
	v, err := c.ReadLimits(ctx)
	if errors.Is(err, agent.ErrNotInstalled) {
		return "not_installed", x, nil
	}
	if err != nil {
		return "unavailable", x, nil
	}
	if len(v.Windows) == 0 && v.Allowed == nil && v.Resets == nil {
		return "no_data", x, nil
	}
	x.Value = v
	return "updated", x, nil
}
