package usecase

import (
	"errors"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

type lookup func(string, string) (agent.Connection, error)

func (f lookup) Resolve(p, m string) (agent.Connection, error) { return f(p, m) }

func TestSelectRunResolvesEachSourceOfDefaults(t *testing.T) {
	cfg := domain.Settings{Defaults: domain.Preferences{Provider: "claude", Providers: map[string]domain.ProviderPreferences{
		"codex":  {Permission: policy.WorkspaceWrite, Model: "preferred"},
		"claude": {Permission: policy.AcceptEdits, Model: "sonnet"},
	}}}
	s := Service{Agents: lookup(func(p, m string) (agent.Connection, error) {
		return agent.Connection{Target: policy.Target{Provider: p, Model: m}, Resumable: true, Capabilities: agent.Capabilities{Plan: true}}, nil
	})}
	existing := domain.Thread{ID: "id", Target: policy.Target{Provider: "codex", Model: "saved"}}
	for _, tc := range []struct {
		name            string
		th              domain.Thread
		c               Submit
		queued          bool
		provider, model string
		permission      policy.Permission
	}{
		{"saved", existing, Submit{Thread: "id"}, false, "codex", "saved", ""},
		{"saved_queue", existing, Submit{Thread: "id"}, true, "codex", "saved", ""},
		{"switch", existing, Submit{Thread: "id", Provider: "claude"}, false, "claude", "", ""},
		{"new", domain.Thread{}, Submit{}, false, "claude", "sonnet", policy.AcceptEdits},
		{"new_queue", domain.Thread{}, Submit{}, true, "claude", "", ""},
		{"fork", existing, Submit{Parent: "id"}, false, "codex", "saved", ""},
		{"scratch", domain.Thread{}, Submit{Scratch: true}, false, "claude", "", ""},
		{"plan", domain.Thread{}, Submit{Plan: true}, false, "claude", "sonnet", ""},
		{"direct", domain.Thread{}, Submit{Provider: "codex", Model: "typed", Permission: policy.Default}, false, "codex", "typed", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := s.selectRun(tc.th, tc.c, cfg, tc.queued)
			want := policy.Target{Provider: tc.provider, Model: tc.model}
			if err != nil || got.connection.Target != want || got.mode != tc.permission || got.plan != tc.c.Plan || got.connection.Resumable == tc.c.Plan {
				t.Fatal(got, err)
			}
		})
	}
}

func TestSelectRunPreservesRegistryAndPolicyErrors(t *testing.T) {
	unavailable := errors.New("no profile")
	s := Service{Agents: lookup(func(p, m string) (agent.Connection, error) {
		if p == "missing" {
			return agent.Connection{}, unavailable
		}
		return agent.Connection{Target: policy.Target{Provider: p, Model: m}}, nil
	})}
	for _, tc := range []struct {
		c    Submit
		want error
	}{
		{Submit{Provider: "missing"}, unavailable},
		{Submit{Provider: "pi", Plan: true}, ErrPlanUnavailable},
		{Submit{Provider: "pi", Permission: policy.Auto}, nil},
	} {
		got, err := s.selectRun(domain.Thread{}, tc.c, domain.Settings{}, false)
		if err == nil || tc.want != nil && !errors.Is(err, tc.want) || got.connection.Target.Provider != "" {
			t.Fatal(tc, got, err)
		}
	}
}

func TestSettingsWarningIsOnlyForInvalidOrUnreadableSettings(t *testing.T) {
	var s Service
	if _, warn := s.settings(); warn {
		t.Fatal("missing settings reader")
	}
	for _, bad := range []domain.Preferences{{Provider: "invalid"}, {HistoryBudget: 1}, {Providers: map[string]domain.ProviderPreferences{"codex": {Permission: policy.Bypass}}}} {
		bad.Instructions = "discard me"
		s.Settings = func() (domain.Settings, error) { return domain.Settings{Defaults: bad}, nil }
		got, warn := s.settings()
		if !warn || got.Defaults.Instructions != "" || got.Validate() != nil {
			t.Fatal(got, warn)
		}
	}
}
