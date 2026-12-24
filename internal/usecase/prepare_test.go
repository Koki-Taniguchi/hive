package usecase_test

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/skills"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

type preparedAgents struct {
	runFunc
	prepared []agent.Request
}

func (p *preparedAgents) Prepare(r agent.Request) { p.prepared = append(p.prepared, r) }

func (p *preparedAgents) Resolve(name, model string) (agent.Connection, error) {
	conn, err := p.runFunc.Resolve(name, model)
	conn.Driver, conn.Resumable = p, false
	return conn, err
}

// The CLI may only be reused if it was started with the settings of the turn.
func TestPreparedTurnMatchesTheRealOne(t *testing.T) {
	s := idleService(t)
	var ran agent.Request
	agents := &preparedAgents{runFunc: func(_ context.Context, r agent.Request, _ agent.Hooks) (agent.Result, error) {
		ran = r
		return agent.Result{Text: "ok"}, nil
	}}
	s.Agents = agents
	s.ContextLoader = stubWorkspaceContext{list: []skills.Skill{{Name: "own", Description: "d", Scope: skills.ScopeUser, Dir: "/skills/own"}, {Name: "repo", Description: "d", Scope: skills.ScopeProject, Dir: "/project/repo"}}}
	s.Upstreams = &snapshots{choose: func(string, string) *agent.Upstreams {
		return &agent.Upstreams{Identity: "x", Servers: map[string]agent.Upstream{"docs": nil}, Connectors: allConnectors("", "").Connectors}
	}}
	send(t, s, follow("one"))
	for i, c := range []usecase.Submit{
		{Thread: "root"},
		{Thread: "root", Provider: "agy", Model: "m", Effort: policy.EffortHigh, MCP: true, Delegate: true, AutoDelegate: true, DelegateTargets: "pi"},
		{Project: "/new", Provider: "codex"},
	} {
		agents.prepared = nil
		if err := s.PrepareTurn(t.Context(), c); err != nil || len(agents.prepared) != 1 {
			t.Fatal(agents.prepared, err)
		}
		early := agents.prepared[0]
		if early.Prompt != "" || early.Context != "" || early.Instructions != "" || early.Delegate != nil || early.ResumeID != "" {
			t.Fatal("prepared with conversation data", early)
		}
		c.Key, c.Text = fmt.Sprintf("real%d", i), "go"
		send(t, s, c)
		if early.Dir != ran.Dir || early.Model != ran.Model || early.Effort != ran.Effort || early.Permission != ran.Permission || early.Access != ran.Access || early.Upstreams == nil || !slices.Equal(early.SkillDirs, []string{"/skills/own"}) || !slices.Equal(ran.SkillDirs, early.SkillDirs) || (early.Grant.Secret == "") != (ran.Grant.Secret == "") {
			t.Fatalf("%+v\n%+v", early, ran)
		}
		if _, err := s.ToolAccess(t.Context(), early.Grant); err == nil {
			t.Fatal("the placeholder grant is valid")
		}
	}
	show, err := s.Show(t.Context(), "root")
	if err != nil || len(show.Turns) != 3 {
		t.Fatal("preparing recorded a turn", len(show.Turns), err)
	}
}

func TestPrepareTurnDeclines(t *testing.T) {
	s := idleService(t)
	agents := &preparedAgents{}
	s.Agents = agents
	for _, c := range []usecase.Submit{
		{Parent: "root"}, {Project: "/p", Worktree: true}, {Scratch: true},
		{Thread: "root", Plan: true}, {Thread: "root", Temporary: true}, {Thread: "root", ReadOnly: true},
	} {
		if err := s.PrepareTurn(t.Context(), c); err != nil {
			t.Fatal(c, err)
		}
	}
	if err := s.PrepareTurn(t.Context(), usecase.Submit{Thread: "missing"}); err == nil {
		t.Fatal("prepared a missing thread")
	}
	s.Agents = runFunc(nil)
	if err := s.PrepareTurn(t.Context(), usecase.Submit{Thread: "root"}); err != nil {
		t.Fatal(err)
	}
	saveThread(t, s, domain.Thread{ID: "busy", Project: "/project", Target: policy.Target{Provider: "codex"}, Epoch: 1, Active: "run"})
	if err := s.PrepareTurn(t.Context(), usecase.Submit{Thread: "busy"}); err == nil {
		t.Fatal("prepared behind a running turn")
	}
	if len(agents.prepared) != 0 {
		t.Fatal(agents.prepared)
	}
}
