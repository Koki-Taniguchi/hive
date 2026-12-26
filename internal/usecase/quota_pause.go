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
	return recoveredFor(v, "", at)
}

func recoveredFor(v Observation, model string, at time.Time) bool {
	if v.AccountAt.After(at) && v.Allowed != nil && !v.AccountAt.Before(v.LimitsAt) {
		return *v.Allowed
	}
	if !v.LimitsAt.After(at) || len(v.Usage.Limits) == 0 {
		return false
	}
	matched := false
	for _, q := range v.Usage.Limits {
		if !windowAppliesToModel(v.Target.Provider, model, q.Name) {
			continue
		}
		matched = true
		if q.UsedPercent >= 95 {
			return false
		}
	}
	return matched
}

// Keep routing and /usage consistent regardless of the order in which
// the account and the model records were read from the journal.
func (v *Observation) includePause(q domain.QuotaSnapshot, now time.Time) {
	model := ""
	if q.Pause.Inferred {
		model = q.Pause.Model
	}
	if now.Before(q.Pause.Until) && !recoveredFor(*v, model, q.At) {
		v.Pauses = append(v.Pauses, q.Pause)
	}
}

func (v *Observation) orderPauses() {
	slices.SortFunc(v.Pauses, func(a, b domain.QuotaPause) int {
		return cmp.Or(strings.Compare(a.Model, b.Model), a.Until.Compare(b.Until), strings.Compare(string(a.Kind), string(b.Kind)))
	})
}

func agyWindowFamily(name string) string {
	low := strings.ToLower(strings.TrimSpace(name))
	switch {
	case strings.HasPrefix(low, "gemini-"):
		return "gemini"
	case strings.HasPrefix(low, "3p-"):
		return "3p"
	default:
		return ""
	}
}

func agyModelFamily(model string) string {
	base, _ := domain.ModelEffort("agy", model, "")
	low := strings.ToLower(strings.TrimSpace(base))
	switch {
	case strings.HasPrefix(low, "gemini"):
		return "gemini"
	case strings.HasPrefix(low, "claude"), strings.HasPrefix(low, "gpt"):
		return "3p"
	default:
		return ""
	}
}

// agy tracks Gemini and third-party quotas separately; an empty or unknown
// model name is conservatively blocked by either family.
func windowAppliesToModel(provider, model, windowName string) bool {
	if policy.CanonicalProvider(provider) != "agy" {
		return true
	}
	wf := agyWindowFamily(windowName)
	if wf == "" {
		return true
	}
	mf := agyModelFamily(model)
	return mf == "" || mf == wf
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
	return v.SaturatedFor("", now)
}

func (v Observation) SaturatedFor(model string, now time.Time) bool {
	_, _, sat := v.saturatedFor(model, now)
	return sat
}

func (v Observation) saturatedFor(model string, now time.Time) (agent.LimitKind, time.Time, bool) {
	if v.Allowed != nil && !*v.Allowed && !v.AccountAt.Before(v.LimitsAt) && now.Before(v.AccountAt.Add(5*time.Minute)) {
		return agent.UsageLimit, time.Time{}, true
	}
	if stop, _ := v.ActiveStop(now); stop != nil {
		var resetAt time.Time
		for _, w := range stop.Windows {
			if w.ResetsAt != nil && now.Before(*w.ResetsAt) && w.ResetsAt.After(resetAt) {
				resetAt = *w.ResetsAt
			}
		}
		return stop.Kind, resetAt, true
	}
	if v.AccountAt.After(v.LimitsAt) && v.Allowed != nil {
		return "", time.Time{}, false
	}
	var resetAt time.Time
	sat := false
	for _, w := range v.Usage.Limits {
		if !windowAppliesToModel(v.Target.Provider, model, w.Name) || w.UsedPercent < 95 {
			continue
		}
		if w.ResetsAt != nil {
			if now.Before(*w.ResetsAt) {
				sat = true
				if w.ResetsAt.After(resetAt) {
					resetAt = *w.ResetsAt
				}
			}
		} else if v.LimitsAt.IsZero() || now.Before(v.LimitsAt.Add(5*time.Minute)) {
			sat = true
		}
	}
	if sat {
		return agent.UsageLimit, resetAt, true
	}
	return "", time.Time{}, false
}

// BlockedFor reports whether the observation blocks the given model at now,
// along with the blocking limit kind and known reset time, if any.
func (v Observation) BlockedFor(model string, now time.Time) (agent.LimitKind, time.Time, bool) {
	p := policy.CanonicalProvider(v.Target.Provider)
	normModel, _ := domain.ModelEffort(p, model, "")
	var kind agent.LimitKind
	var resetAt time.Time
	blocked := false
	for _, pause := range v.Pauses {
		if !now.Before(pause.Until) {
			continue
		}
		if pause.Inferred {
			paused, _ := domain.ModelEffort(p, pause.Model, "")
			if paused != normModel {
				continue
			}
		}
		blocked = true
		if kind == "" {
			kind = pause.Kind
		}
		if pause.Until.After(resetAt) {
			resetAt = pause.Until
		}
	}
	if satKind, satReset, sat := v.saturatedFor(model, now); sat {
		blocked = true
		if kind == "" {
			kind = satKind
		}
		if satReset.After(resetAt) {
			resetAt = satReset
		}
	}
	return kind, resetAt, blocked
}

// Recheck during a long-lived parent even when its roster was assembled
// before another child (or another Hive client) reported a limit.
func (s *Service) checkChildQuota(ctx context.Context, r tx.ReadOnlyTx, origin domain.Effect, target policy.Target) error {
	if origin.Key == "" {
		return nil
	}
	parent, ok, err := s.Conversation.Turn(ctx, r, origin.Key)
	if err != nil || !ok || !parent.At.Tools.AutoDelegate {
		return err
	}
	latest := make(observations)
	var pauses []domain.QuotaSnapshot
	if err := s.visitUsageTx(ctx, r, "", func(_ domain.Thread, t domain.Turn) {
		if t.At.Target.Provider == target.Provider && t.At.Target.Profile == target.Profile {
			latest.recordTurn(t)
		}
	}, func(q domain.QuotaSnapshot) {
		if q.Provider != target.Provider || q.Profile != target.Profile {
			return
		}
		if q.Pause.Kind != "" {
			pauses = append(pauses, q)
			return
		}
		latest.recordQuota(q, false)
	}); err != nil {
		return err
	}
	v := latest[profile{target.Provider, target.Profile}]
	v.Target = policy.Target{Provider: target.Provider, Profile: target.Profile}
	now := s.Now()
	for _, x := range pauses {
		v.includePause(x, now)
	}
	v.orderPauses()
	kind, _, blocked := v.BlockedFor(target.Model, now)
	if !blocked {
		return nil
	}
	return &agent.StopLimit{Kind: kind}
}
