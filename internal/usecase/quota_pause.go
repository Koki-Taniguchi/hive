package usecase

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

// No polling or speculative model calls. After the window expires the next
// normal request can try the target again. Never extend a pause on a cache hit.
func retryTime(at time.Time, stop *agent.StopLimit) time.Time {
	delay := 5 * time.Minute
	if stop.Kind == agent.RateLimit {
		delay = time.Minute
	}
	if len(stop.Windows) == 0 {
		return at.Add(delay)
	}
	var until time.Time
	for _, w := range stop.Windows {
		reset := at.Add(delay)
		if w.ResetsAt != nil {
			reset = *w.ResetsAt
		}
		if reset.After(until) {
			until = reset
		}
	}
	return until
}

func quotaStop(t domain.Turn, stop *agent.StopLimit, inferred bool) domain.QuotaSnapshot {
	target := t.At.Target
	pause := domain.QuotaPause{Kind: stop.Kind, Until: retryTime(t.Ended, stop), Inferred: inferred}
	if inferred {
		pause.Model = target.Model
	}
	return domain.QuotaSnapshot{Provider: target.Provider, Profile: target.Profile, At: t.Ended, Pause: pause}
}

// The MCP caller can identify one of its own children, never an account,
// model, reset timestamp or arbitrary provider message. Preserve the original
// completed turn and keep this inference separate from provider measurements.
func (s *Service) reportQuota(ctx context.Context, g agent.Grant, a agent.ToolInput) (domain.QuotaPause, error) {
	var snapshot domain.QuotaSnapshot
	err := s.Tx.RunWritable(ctx, func(w tx.WritableTx) error {
		parent, err := s.authorizeTool(ctx, w, g)
		if err != nil {
			return err
		}
		thread, ok, err := s.Threads.Thread(ctx, w, a.Thread)
		if err != nil {
			return err
		}
		if !ok || thread.Parent != parent.At.Thread || thread.DelegatedBy != parent.Key || !parent.At.Tools.AutoDelegate {
			return ErrToolDenied
		}
		child, ok, err := s.Conversation.Turn(ctx, w, a.Thread)
		if err != nil {
			return err
		}
		if !ok || !child.MatchesRequest(a.Thread, a.Thread) || child.Status != domain.Completed ||
			child.Reply.Usage.Limit != nil || len(child.Reply.Activity.Items) > 0 || child.Reply.Activity.Limited || strings.TrimSpace(child.Reply.Text) == "" {
			return ErrToolDenied
		}
		snapshot = quotaStop(child, &agent.StopLimit{Kind: a.Limit}, true)
		if !s.Now().Before(snapshot.Pause.Until) {
			return ErrToolDenied
		}
		rows, err := s.Quotas.Quotas(ctx, w)
		if err != nil {
			return err
		}
		for _, x := range rows {
			if x.StorageKey() == snapshot.StorageKey() && !x.At.Before(snapshot.At) {
				if x.At.Equal(snapshot.At) && x.Pause == snapshot.Pause {
					return nil
				}
				return ErrToolDenied
			}
		}
		return s.Quotas.SaveQuota(ctx, w, snapshot)
	})
	return snapshot.Pause, err
}

// Only a newer positive measurement can reopen a paused target early.
// Empty probes, old readings and reset-credit counts are inconclusive.
func recovered(v Observation, at time.Time) bool {
	if v.AccountAt.After(at) && v.Allowed != nil && !v.AccountAt.Before(v.LimitsAt) {
		return *v.Allowed
	}
	if !v.LimitsAt.After(at) || len(v.Usage.Limits) == 0 {
		return false
	}
	return !slices.ContainsFunc(v.Usage.Limits, func(q agent.Quota) bool { return q.UsedPercent >= 95 })
}

// Keep routing and /usage consistent regardless of the order in which
// the account and the model records were read from the journal.
func (v *Observation) includePause(q domain.QuotaSnapshot, now time.Time) {
	if now.Before(q.Pause.Until) && !recovered(*v, q.At) {
		v.Pauses = append(v.Pauses, q.Pause)
	}
}

func (v *Observation) orderPauses() {
	slices.SortFunc(v.Pauses, func(a, b domain.QuotaPause) int {
		return cmp.Or(strings.Compare(a.Model, b.Model), a.Until.Compare(b.Until), strings.Compare(string(a.Kind), string(b.Kind)))
	})
}

// ActiveStop returns the current provider-wide stop and its next retry time.
// A zero time with a non-nil stop means the observation has no timestamp.
func (v Observation) ActiveStop(now time.Time) (*agent.StopLimit, time.Time) {
	l := v.Usage.Limit
	if l == nil || l.Kind == agent.SessionBudget || recovered(v, v.Ended) {
		return nil, time.Time{}
	}
	if v.Ended.IsZero() {
		return l, time.Time{}
	}
	until := retryTime(v.Ended, l)
	if !now.Before(until) {
		return nil, time.Time{}
	}
	return l, until
}

func (v Observation) Saturated(now time.Time) bool {
	if v.Allowed != nil && !*v.Allowed && !v.AccountAt.Before(v.LimitsAt) && now.Before(v.AccountAt.Add(5*time.Minute)) {
		return true
	}
	if stop, _ := v.ActiveStop(now); stop != nil {
		return true
	}
	if v.AccountAt.After(v.LimitsAt) && v.Allowed != nil {
		return false
	}
	for _, w := range v.Usage.Limits {
		if w.UsedPercent < 95 {
			continue
		}
		if w.ResetsAt != nil {
			if now.Before(*w.ResetsAt) {
				return true
			}
		} else if v.LimitsAt.IsZero() || now.Before(v.LimitsAt.Add(5*time.Minute)) {
			return true
		}
	}
	return false
}

// Recheck during a long-lived parent even when its roster was assembled
// before another child (or another Hive client) reported a limit.
func (s *Service) checkChildQuota(ctx context.Context, r tx.ReadOnlyTx, origin domain.Effect, target policy.Target) error {
	if origin.Key == "" || s.Quotas == nil {
		return nil
	}
	rows, err := s.Quotas.Quotas(ctx, r)
	if err != nil {
		return err
	}
	var v Observation
	var pauses []domain.QuotaSnapshot
	for _, x := range rows {
		if x.Provider != target.Provider || x.Profile != target.Profile {
			continue
		}
		if x.Pause.Kind == "" {
			v.AccountAt, v.LimitsAt = x.At, x.At
			v.Allowed, v.Usage.Limits = x.Value.Allowed, x.Value.Windows
		} else {
			paused, _ := domain.ModelEffort(x.Provider, x.Pause.Model, "")
			model, _ := domain.ModelEffort(target.Provider, target.Model, "")
			if !x.Pause.Inferred || paused == model {
				pauses = append(pauses, x)
			}
		}
	}
	now := s.Now()
	for _, x := range pauses {
		v.includePause(x, now)
	}
	if len(v.Pauses) == 0 && !v.Saturated(now) {
		return nil
	}
	parent, ok, err := s.Conversation.Turn(ctx, r, origin.Key)
	if err != nil || !ok || !parent.At.Tools.AutoDelegate {
		return err
	}
	kind := agent.UsageLimit
	if len(v.Pauses) > 0 {
		v.orderPauses()
		kind = v.Pauses[0].Kind
	}
	return &agent.StopLimit{Kind: kind}
}
