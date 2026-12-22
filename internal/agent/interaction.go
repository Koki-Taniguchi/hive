package agent

import (
	"context"

	"github.com/Koki-Taniguchi/hive/internal/policy"
)

// ForTurn restricts client questions and decisions to one live provider
// invocation. The caller must cancel ctx when the invocation ends. Check
// the lifetime again after any blocking terminal or IPC interaction.
func (h Hooks) ForTurn(ctx context.Context, key string, plan bool) Hooks {
	scoped := h
	scoped.Started = nil
	scoped.Goal = nil
	scoped.Input = func(q Question) []string {
		if q.Run != key || ctx.Err() != nil {
			return nil
		}
		values := h.Answer(q)
		if ctx.Err() != nil {
			return nil
		}
		return values
	}
	if plan || key == "" {
		scoped.Confirm = nil
		return scoped
	}
	scoped.Confirm = func(a Approval) Decision {
		if a.Run != key || ctx.Err() != nil {
			return Decision{}
		}
		d := h.Review(a)
		if d.Message != "" && ctx.Err() == nil {
			return d
		}
		return Decision{Allow: policy.AllowOnce(key, a.Run, ctx.Err() == nil, d.Allow)}
	}
	return scoped
}
