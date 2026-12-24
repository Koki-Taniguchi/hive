package usecase_test

import (
	"context"
	"errors"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestEveryTurnPassesTheAdministratorsRule(t *testing.T) {
	calls := 0
	s := open(t, newStore(t), func(context.Context, agent.Request, agent.Hooks) (agent.Result, error) {
		calls++
		return agent.Result{}, nil
	})
	s.Agents = defaultRegistry{func(context.Context, agent.Request, agent.Hooks) (agent.Result, error) {
		calls++
		return agent.Result{}, nil
	}}
	root := first("root")
	root.Provider, root.Model = "claude", "opus"
	send(t, s, root)
	idle := root
	idle.Key = "idle"
	send(t, s, idle)
	queueItems(t, s, "queued")

	blocked := errors.New("blocked")
	var target policy.Target
	var mode policy.Permission
	s.CheckRun = func(got policy.Target, p policy.Permission) error {
		target, mode = got, p
		return blocked
	}
	ctx, before := t.Context(), calls
	fresh := first("fresh")
	fresh.Provider, fresh.Model, fresh.Permission = "claude", "haiku", policy.Bypass
	refused := func(name, model string, want policy.Permission, err error) {
		t.Helper()
		if !errors.Is(err, blocked) || calls != before || target.Provider != "claude" || target.Model != model || mode != want {
			t.Error(name, err, target, mode, calls)
		}
	}
	_, err := s.Send(ctx, fresh, agent.Hooks{})
	refused("new", "haiku", policy.Bypass, err)
	_, err = s.Send(ctx, follow("next"), agent.Hooks{})
	refused("continued", "opus", "", err)
	_, err = s.RunNext(ctx, "root", "S", agent.Hooks{})
	refused("queued", "opus", "", err)
	more := follow("more")
	more.Permission = policy.Auto
	_, err = s.Enqueue(ctx, more, "S")
	refused("enqueue", "opus", policy.Auto, err)
	refused("configure", "sonnet", "", s.Configure(ctx, "idle", "", "sonnet"))

	// A finished request is only looked up, so a retry still gets its answer.
	if v, err := s.Send(ctx, root, agent.Hooks{}); err != nil || !v.Replayed {
		t.Fatal(v, err)
	}
	s.CheckRun = nil
	s.CheckProvider = func(string) error { return blocked }
	s.Settings = func() (domain.Settings, error) {
		return domain.Settings{Defaults: domain.Preferences{Providers: map[string]domain.ProviderPreferences{"claude": {Enabled: new(false)}}}}, nil
	}
	if _, err := s.Send(ctx, follow("why"), agent.Hooks{}); !errors.Is(err, blocked) || errors.Is(err, usecase.ErrProviderDisabled) {
		t.Fatal("must name the policy instead of the user's settings:", err)
	}
}
