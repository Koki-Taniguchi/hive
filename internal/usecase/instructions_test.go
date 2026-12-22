package usecase_test

import (
	"context"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/skills"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestInstructionsAreNotAgentWritableOrStoredAsPrompts(t *testing.T) {
	fixture := newStore(t)
	var requests []agent.Request
	s := open(t, fixture, func(ctx context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
		requests = append(requests, r)
		return agent.Result{Text: "reply"}, nil
	})
	s.Home, s.Workspaces = testHome, &testWork{}
	cfg := domain.Settings{Defaults: domain.Preferences{Instructions: "local-owner"}, Projects: map[string]domain.Preferences{"/project": {Instructions: "project-only @pi"}}}
	var problem error
	s.Settings = func() (domain.Settings, error) { return cfg, problem }
	msg := first("work")
	msg.Worktree = true
	msg.Delegate = true
	msg.SkipMemory = true
	v := send(t, s, msg)
	r := requests[0]
	if !v.Turn.UserInstructions || !v.Turn.ProjectInstructions || v.Turn.SettingsWarning || v.Turn.Prompt != "alpha" || r.Context != "" || r.Dir == msg.Project || !strings.Contains(r.Instructions, "local-owner") || !strings.Contains(r.Instructions, "project-only") || r.Delegate != nil || r.Grant.Secret != "" {
		t.Fatal(v, r)
	}
	cfg.Projects["/project"] = domain.Preferences{Instructions: "updated-owner"}
	if !send(t, s, msg).Replayed || len(requests) != 1 {
		t.Fatal("resubmitted")
	}
	note := "untrusted instruction @pi"
	if err := s.EditNote(t.Context(), "/project", "memory", &note); err != nil {
		t.Fatal(err)
	}
	send(t, s, usecase.Submit{Thread: "work", Key: "next", Text: "continue", IncludeMemory: true, Delegate: true, Provider: "claude"})
	r = requests[1]
	if !strings.Contains(r.Instructions, "updated-owner") || strings.Contains(r.Instructions+r.Prompt, note) || !strings.Contains(r.Context, note) || strings.Contains(r.Context, "project-only") || r.Delegate != nil {
		t.Fatal(r)
	}
	other := first("other")
	other.Project = "/other"
	v = send(t, s, other)
	if v.Turn.ProjectInstructions || !v.Turn.UserInstructions || strings.Contains(requests[2].Instructions+requests[2].Prompt, "updated-owner") {
		t.Fatal(v)
	}
	problem = domain.ErrSettings
	v = send(t, s, first("broken"))
	if requests[3].Prompt != "alpha" || !v.Turn.SettingsWarning {
		t.Fatal(v)
	}
	data := fixture.Records(t)
	if strings.Contains(data, "local-owner") || strings.Contains(data, "project-only") || strings.Contains(data, "updated-owner") {
		t.Fatal("settings body in committed data")
	}
}

type stubWorkspaceContext struct {
	agents string
	list   []skills.Skill
}

func (s stubWorkspaceContext) LoadWorkspace(string) (string, []skills.Skill) {
	return s.agents, s.list
}

func TestWorkspaceContextInjectsAgentsMDAndSkills(t *testing.T) {
	fixture := newStore(t)
	var seen agent.Request
	s := open(t, fixture, func(_ context.Context, r agent.Request, _ agent.Hooks) (agent.Result, error) {
		seen = r
		return agent.Result{Text: "ok"}, nil
	})
	s.ContextLoader = stubWorkspaceContext{
		agents: "[AGENTS.md (project): /project/AGENTS.md]\nKeep go.mod stdlib-only.",
		list: []skills.Skill{
			{Name: "rex", Description: "Manage rex panes", Scope: skills.ScopeUser, Path: "/home/.agents/skills/rex/SKILL.md", Body: "Run rex list to inspect panes."},
		},
	}
	msg := first("sk1")
	msg.Text = "Use $rex to inspect panes"
	send(t, s, msg)
	for _, want := range []string{"Keep go.mod stdlib-only.", "<available_skills>", `<activated_skill name="rex"`, "Run rex list to inspect panes."} {
		if !strings.Contains(seen.Instructions, want) {
			t.Fatalf("prompt missing %q:\n%s", want, seen.Instructions)
		}
	}
}

func TestInstructionsStayInFrontOfChangingHistory(t *testing.T) {
	var texts []string
	var stable string
	s := open(t, newStore(t), func(_ context.Context, r agent.Request, _ agent.Hooks) (agent.Result, error) {
		texts, stable = append(texts, r.Text()), r.Instructions
		return agent.Result{Text: "reply to " + r.Key}, nil
	})
	s.ContextLoader = stubWorkspaceContext{agents: "Keep go.mod stdlib-only.", list: []skills.Skill{{Name: "rex", Description: "Manage panes"}}}
	for i, key := range []string{"k1", "k2", "k3"} {
		msg := first(key)
		if i > 0 {
			msg.Thread, msg.Project = "k1", ""
		}
		msg.Provider, msg.Text, msg.RoleInstructions = "claude", "question "+key, "Role: coding"
		send(t, s, msg)
	}
	for _, want := range []string{"Keep go.mod stdlib-only.", "<available_skills>", "Role: coding"} {
		if !strings.Contains(stable, want) {
			t.Errorf("instructions miss %q: %s", want, stable)
		}
	}
	for i, text := range texts {
		rest, ok := strings.CutPrefix(text, stable)
		if !ok || strings.Contains(stable, "question") || !strings.HasSuffix(rest, "Current user message:\nquestion k"+string(rune('1'+i))) {
			t.Errorf("turn %d does not start with the stable instructions: %s", i+1, text)
		}
		if i > 0 && !strings.Contains(rest, "reply to k1") {
			t.Errorf("turn %d lost its history: %s", i+1, rest)
		}
	}
}
