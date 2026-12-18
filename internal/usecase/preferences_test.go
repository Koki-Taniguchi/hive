package usecase_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// Mirror the registry's built-in fallback. A validated choice must not
// turn into a different provider when the caller omitted --provider.
type defaultRegistry struct{ runFunc }

func (r defaultRegistry) Resolve(p, m string) (agent.Connection, error) {
	if p == "" {
		p = "codex"
	}
	return r.runFunc.Resolve(p, m)
}

func TestScratchRunsTheProviderThatPassedSettingsValidation(t *testing.T) {
	cfg := domain.Settings{Defaults: domain.Preferences{Provider: "claude", Providers: map[string]domain.ProviderPreferences{
		"codex":  {Enabled: new(false)},
		"claude": {Permission: policy.AcceptEdits, Model: "sonnet"},
	}}}
	calls := 0
	s := open(t, newStore(t), nil)
	s.Workspaces, s.Home = &testWork{}, testHome
	s.Agents = defaultRegistry{func(_ context.Context, r agent.Request, _ agent.Hooks) (agent.Result, error) {
		calls++
		if r.Permission != "" || r.Model != "" {
			t.Fatal("inherited project defaults", r)
		}
		return agent.Result{}, nil
	}}
	s.Settings = func() (domain.Settings, error) { return cfg, nil }
	c := usecase.Submit{Scratch: true, Key: "scratch", Text: "hello"}
	if v := send(t, s, c); v.Turn.At.Target.Provider != "claude" || calls != 1 {
		t.Fatal(v.Turn.At.Target, calls)
	}
	c.Key, c.Provider = "explicit", "codex"
	if _, err := s.Send(t.Context(), c, agent.Hooks{}); !errors.Is(err, usecase.ErrProviderDisabled) || calls != 1 {
		t.Fatal(err, calls)
	}
}

func TestProjectPreferencesApplyOnlyToNewDirectConversations(t *testing.T) {
	var last agent.Request
	s := open(t, newStore(t), func(ctx context.Context, r agent.Request, _ agent.Hooks) (agent.Result, error) {
		last = r
		return agent.Result{Text: "a reply"}, nil
	})
	cfg := domain.Settings{Defaults: domain.Preferences{Provider: "claude", Providers: map[string]domain.ProviderPreferences{
		"codex":  {Model: "other", Permission: policy.Auto},
		"claude": {Model: "sonnet", Permission: policy.AcceptEdits},
	}}, Projects: map[string]domain.Preferences{"/project": {HistoryBudget: 1024}}}
	s.Settings = func() (domain.Settings, error) { return cfg, nil }
	root := first("root")
	root.Provider = ""
	root.Text = strings.Repeat("user", 400)
	root.ExpectedPermission = policy.Default
	if _, err := s.Send(t.Context(), root, agent.Hooks{}); !errors.Is(err, usecase.ErrChanged) || last.Key != "" {
		t.Fatal(err, last)
	}
	root.ExpectedPermission = policy.AcceptEdits
	v := send(t, s, root)
	if v.Turn.At.Target.Provider != "claude" || last.Model != "sonnet" || last.Permission != policy.AcceptEdits {
		t.Fatal(v, last)
	}
	cfg.Defaults.Provider = "codex"
	cfg.Defaults.Providers["claude"] = domain.ProviderPreferences{Model: "opus", Permission: policy.Auto}
	if !send(t, s, root).Replayed {
		t.Fatal("config changes cannot resubmit a completed turn")
	}
	v = send(t, s, follow("next"))
	if !v.Turn.Excerpt || len(last.Context) > 1024 || last.Model != "sonnet" || last.Permission != policy.AcceptEdits {
		t.Fatal(v, last)
	}
	wide := follow("wide")
	wide.HistoryBudget = 6400
	if send(t, s, wide).Turn.Excerpt || len(last.Context) <= 1024 {
		t.Fatal(last)
	}
	for _, reuse := range []bool{false, true} {
		id := "fork"
		if reuse {
			id = "clear"
		}
		v = send(t, s, usecase.Submit{Key: id, Text: "question", Parent: "root", WorkspaceOnly: reuse})
		if last.Permission != "" || last.Model != "sonnet" || v.Turn.At.Target.Provider != "claude" {
			t.Fatal(v, last)
		}
	}
	user := first("explicit")
	user.Provider, user.Model, user.Permission = "claude", "my-model", policy.Default
	send(t, s, user)
	if last.Model != "my-model" || last.Permission != "" {
		t.Fatal(last)
	}
}

func TestDisabledProviderPreventsNewWorkAndPreservesRetries(t *testing.T) {
	calls := 0
	s := open(t, newStore(t), func(ctx context.Context, r agent.Request, _ agent.Hooks) (agent.Result, error) {
		calls++
		return agent.Result{}, nil
	})
	enabled := true
	cfg := domain.Settings{Defaults: domain.Preferences{Providers: map[string]domain.ProviderPreferences{"codex": {Enabled: &enabled}}}}
	s.Settings = func() (domain.Settings, error) { return cfg, nil }
	root := first("root")
	root.Provider = ""
	send(t, s, root)
	ctx := t.Context()
	queueItems(t, s, "queued")
	enabled = false
	want := usecase.ErrProviderDisabled
	if _, err := s.RunNext(ctx, "root", "S", agent.Hooks{}); !errors.Is(err, want) {
		t.Fatal(err)
	}
	assertQueue(t, s, "S", false, "queued")
	if v, err := s.Enqueue(ctx, follow("queued"), "S"); err != nil || !v.Replayed {
		t.Fatal(v, err)
	}
	if _, err := s.Enqueue(ctx, follow("more"), "S"); !errors.Is(err, want) {
		t.Fatal(err)
	}
	if !send(t, s, root).Replayed || calls != 1 {
		t.Fatal(calls)
	}
	enabled = true
	runNext(t, s, "S", "queued")
	enabled = false
	if _, err := s.Send(ctx, follow("more"), agent.Hooks{}); !errors.Is(err, want) {
		t.Fatal(err)
	}
	if err := s.Configure(ctx, "root", "codex", "other"); !errors.Is(err, want) {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatal(calls)
	}
	sw := follow("other")
	sw.Provider = "claude"
	send(t, s, sw)
	if calls != 3 {
		t.Fatal(calls)
	}
}
