package usecase_test

import (
	"context"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

type snapshots struct {
	loads  int
	choose agent.SelectUpstreams
}

func (s *snapshots) Snapshot() agent.SelectUpstreams { s.loads++; return s.choose }

func TestUpstreamGrantBelongsToParentOnly(t *testing.T) {
	s := idleService(t)
	entries := &agent.Upstreams{Identity: "preferences-1", Servers: map[string]agent.Upstream{"docs": nil}, Warning: "skipped offline server"}
	registry := &snapshots{choose: func(project, dir string) *agent.Upstreams {
		if project != "/project" || dir != project {
			t.Fatal(project, dir)
		}
		return entries
	}}
	s.Upstreams = registry
	calls := 0
	s.Agents = runFunc(func(ctx context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
		calls++
		if r.Key != "parent" {
			if r.Upstreams != nil || r.Grant != (agent.Grant{}) || r.Delegate != nil {
				t.Fatal("child inherited parent's capabilities")
			}
			return agent.Result{Text: "done"}, nil
		}
		if r.Upstreams != entries || r.Delegate == nil {
			t.Fatal("missing snapshot or delegation")
		}
		got, err := s.ToolAccess(ctx, r.Grant)
		if err != nil || got != (policy.Tools{Enabled: true, UpstreamID: entries.Identity, Targets: "pi"}) {
			t.Fatal(got, err)
		}
		child, err := (*r.Delegate)(ctx, agent.ToolInput{Target: "pi", Task: "review"})
		if err != nil || child.Text != "done" {
			t.Fatal(child, err)
		}
		return agent.Result{}, nil
	})
	c := follow("parent")
	c.Text, c.Delegate = "@pi review", true
	v, err := s.Send(t.Context(), c, agent.Hooks{Confirm: func(agent.Approval) agent.Decision { return agent.Decision{Allow: true} }})
	if err != nil || v.Turn.Status != domain.Completed || v.Turn.At.Tools.UpstreamID != entries.Identity || v.Turn.ToolWarning != entries.Warning || calls != 2 || registry.loads != 1 {
		t.Fatal(v, err, calls, registry.loads)
	}
}

func TestExplicitPlanSkipsLoadingUpstreams(t *testing.T) {
	s := idleService(t)
	registry := new(snapshots)
	s.Upstreams = registry
	s.Agents = planningDriver{func(context.Context, agent.Request, agent.Hooks) (agent.Result, error) { return agent.Result{}, nil }}
	c := follow("plan")
	c.Plan = true
	if v := send(t, s, c); !v.Turn.Plan || registry.loads != 0 {
		t.Fatal(v, registry.loads)
	}
}
