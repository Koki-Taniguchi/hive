package usecase

import (
	"errors"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

func TestComparisonMemberInheritsOnlyExplicitPermission(t *testing.T) {
	group := Comparison{Base: "sha", Key: "batch"}
	m := Member{Key: "batch-1", Provider: "codex", Model: "local"}
	for _, tc := range []struct {
		mode policy.Permission
		plan bool
		want policy.Permission
	}{
		{"", false, policy.Default}, {"", true, ""}, {policy.Auto, false, policy.Auto}, {policy.Bypass, false, policy.Bypass},
	} {
		c := Submit{Key: "batch", Project: "/repo", Text: "work", Plan: tc.plan, ExpectedPermission: policy.Auto, Permission: tc.mode}
		got := group.Request(c, m)
		want := Submit{Key: "batch-1", Text: "work", Project: "/repo", Provider: "codex", Model: "local", Plan: tc.plan, Permission: tc.want, Base: "sha", Worktree: true}
		if got != want {
			t.Fatal(tc, got)
		}
	}
}

func TestComparisonValidatesTheSubmissionBeforeRegistryAccess(t *testing.T) {
	s := Service{Agents: lookup(func(p, m string) (agent.Connection, error) {
		t.Fatal("unexpected registry lookup", p, m)
		return agent.Connection{}, nil
	})}
	// Invalid combinations should identify the comparison options, not
	// report an unrelated project or worktree error.
	for _, c := range []Submit{{Thread: "id"}, {Parent: "source"}, {Scratch: true}, {Branch: "main"}, {Model: "chosen"}, {Provider: "pi"}, {Delegate: true}} {
		c.Key, c.Text, c.Project = "group", "work", "/repo"
		if _, err := s.members(c, []string{"a", "b"}); !errors.Is(err, errComparisonOptions) {
			t.Fatal(c, err)
		}
	}
	for _, c := range []Submit{{Project: "/repo", Text: " "}, {Project: "/repo", HistoryBudget: 1}} {
		c.Key = "group"
		if c.Text == "" {
			c.Text = "ask"
		}
		if _, err := s.members(c, []string{"a", "b"}); err == nil {
			t.Fatal(c)
		}
	}
	c := Submit{Key: "group", Project: "/repo", Text: "ask"}
	for _, empty := range []string{"", "/model", " pi", "pi/"} {
		if _, err := s.members(c, []string{empty, "b"}); err == nil {
			t.Fatal(empty)
		}
	}
}

func TestComparisonRejectsEitherDisabledNameOrResolvedProvider(t *testing.T) {
	s := Service{Agents: lookup(func(p, m string) (agent.Connection, error) {
		if p == "pi" {
			p = "claude"
		}
		return agent.Connection{Target: policy.Target{Provider: p, Model: m}}, nil
	})}
	c := Submit{Project: "/repo", Key: "group", Text: "work"}
	for _, name := range []string{"pi", "claude"} {
		s.Settings = func() (domain.Settings, error) {
			return domain.Settings{Defaults: domain.Preferences{Providers: map[string]domain.ProviderPreferences{name: {Enabled: new(false)}}}}, nil
		}
		if _, err := s.members(c, []string{"codex", "pi"}); !errors.Is(err, ErrProviderDisabled) {
			t.Fatal(name, err)
		}
	}
	s.Settings = nil
	blocked := errors.New("blocked")
	s.CheckRun = func(v policy.Target, _ policy.Permission) error {
		if v.Provider == "claude" {
			return blocked
		}
		return nil
	}
	if _, err := s.members(c, []string{"codex", "pi"}); !errors.Is(err, blocked) {
		t.Fatal(err)
	}
}
