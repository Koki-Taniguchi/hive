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

type planningDriver struct{ runFunc }

func (d planningDriver) Resolve(p, m string) (agent.Connection, error) {
	c, err := d.runFunc.Resolve(p, m)
	c.Capabilities.Plan = p != "unsupported"
	return c, err
}

type planTools func(project, dir string) *agent.Upstreams

func (p planTools) Snapshot() agent.SelectUpstreams { return agent.SelectUpstreams(p) }

func TestPlanningIsReadOnlyIncludingAutomaticMemory(t *testing.T) {
	ctx := t.Context()
	s := open(t, newStore(t), nil)
	if err := s.SetAutomatic(ctx, "/project", true); err != nil {
		t.Fatal(err)
	}
	s.Settings = func() (domain.Settings, error) {
		return domain.Settings{Defaults: domain.Preferences{Provider: "codex", Providers: map[string]domain.ProviderPreferences{"codex": {Model: "chosen", Permission: policy.Auto}}}}, nil
	}
	s.Upstreams = planTools(func(project, dir string) *agent.Upstreams { t.Fatal("upstream access during planning"); return nil })
	count := 0
	s.Agents = planningDriver{func(ctx context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
		count++
		if !r.Plan || !r.Ephemeral || r.ResumeID != "" || r.Permission != "" || r.Delegate != nil || r.Upstreams != nil || !strings.HasPrefix(r.Prompt, agent.PlanGuide) || strings.Contains(r.Instructions+r.Prompt, "memory_write") || h.Ask(r.Key, "test", "test") {
			t.Fatal(r)
		}
		if count == 1 && (r.Model != "chosen" || h.Input == nil) {
			t.Fatal(r, h)
		}
		if count > 1 && !strings.Contains(r.Context, "draft") {
			t.Fatal(r.Context)
		}
		permission, e := s.ToolAccess(ctx, r.Grant)
		if e != nil || permission.Write || permission.AutoSince != 1 || !permission.Project || permission.Targets != "" || permission.UpstreamID != "" {
			t.Fatal(permission, e)
		}
		v, e := s.CallTool(ctx, r.Grant, "memory_search", agent.ToolInput{})
		if e != nil || v.(usecase.MemoryIndex).Revision != 1 {
			t.Fatal(v, e)
		}
		rev := uint64(1)
		if _, e := s.CallTool(ctx, r.Grant, "memory_write", agent.ToolInput{Revision: &rev, Name: "style", Text: "forbidden"}); !errors.Is(e, usecase.ErrToolDenied) {
			t.Fatal(e)
		}
		return agent.Result{Session: "native", Text: "draft"}, nil
	}}
	c := first("root")
	c.Provider = ""
	c.Plan = true
	c.Shadow = true
	c.InitialGoal = "Keep the plan read-only"
	c.Text = "今後は短く回答してください"
	v, e := s.Send(ctx, c, agent.Hooks{Confirm: func(agent.Approval) agent.Decision { return agent.Decision{Allow: true} }, Input: func(agent.Question) []string { return []string{"x"} }})
	if e != nil || !v.Turn.Plan || v.Turn.Reply.Session != "" || v.Turn.MemoryNote != "" || v.Turn.Prompt != c.Text || v.Turn.At.Permission != "" || v.Turn.Status != domain.Completed {
		t.Fatal(v, e)
	}
	if m, e := s.Notes(ctx, "/project"); e != nil || m.Revision != 1 {
		t.Fatal(m, e)
	}
	q := follow("next")
	q.Text = "@pi review"
	q.SkipAutoGoal = true // This test counts only the main plan driver calls.
	q.Shadow, q.MCP = true, true
	q.Delegate = true
	if v := send(t, s, q); !v.Turn.Plan || v.Turn.Route != policy.Handoff || v.Turn.Reply.Session != "" || count != 2 {
		t.Fatal(v, count)
	}
	if v := send(t, s, c); !v.Replayed || count != 2 {
		t.Fatal(v)
	}
	c.Plan = false
	if _, e := s.Send(ctx, c, agent.Hooks{}); !errors.Is(e, domain.ErrConflict) {
		t.Fatal(e)
	}
}
func TestPlanReopenSwitchAndExplicitExit(t *testing.T) {
	ctx := t.Context()
	fixture := newStore(t)
	var last agent.Request
	calls := 0
	setup := func() *usecase.Service {
		s := open(t, fixture, nil)
		s.Agents = planningDriver{func(ctx context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
			last = r
			calls++
			if r.Key == "fail" {
				return agent.Result{}, errors.New("failure")
			}
			return agent.Result{Text: "answer", Session: "native"}, nil
		}}
		return s
	}
	s := setup()
	c := first("root")
	c.Provider = "codex"
	c.Permission = policy.Auto
	send(t, s, c)
	q := follow("fail")
	q.Plan = true
	if v := send(t, s, q); v.Turn.Status != domain.Failed || !v.Turn.Plan || last.ResumeID != "" || last.Permission != "" {
		t.Fatal(v, last)
	}
	s = setup()
	if err := s.Configure(ctx, "root", "unsupported", ""); !errors.Is(err, usecase.ErrPlanUnavailable) {
		t.Fatal(err)
	}
	for _, q := range []usecase.Submit{
		{Key: "exit", Thread: "root", Text: "plan", Permission: policy.Default, Plan: true},
		{Key: "write", Thread: "root", Text: "plan", WriteMemory: true, IncludeMemory: true, MCP: true},
		{Key: "unsupported", Thread: "root", Text: "plan", Provider: "unsupported"},
	} {
		if _, err := s.Send(ctx, q, agent.Hooks{}); err == nil {
			t.Fatal(q)
		}
		if _, err := s.Enqueue(ctx, q, "S"); err == nil || calls != 2 {
			t.Fatal(q, calls)
		}
	}
	if err := s.Configure(ctx, "root", "other", ""); err != nil {
		t.Fatal(err)
	}
	testPlan := func(c usecase.Submit, want bool) {
		t.Helper()
		v := send(t, s, c)
		if v.Turn.Plan != want || last.Plan != want || v.Turn.Status != domain.Completed {
			t.Fatal(v, last)
		}
	}
	testPlan(follow("resumed"), true)
	testPlan(usecase.Submit{Key: "fork", Parent: "root", Text: "x"}, true)
	testPlan(usecase.Submit{Key: "new", Parent: "root", WorkspaceOnly: true, Text: "x"}, false)
	if err := s.Clear(ctx, "fork"); err != nil {
		t.Fatal(err)
	}
	testPlan(usecase.Submit{Key: "cleared", Thread: "fork", Text: "x"}, false)
	if err := s.Rewind(ctx, "root", "root", usecase.Rewind{}); err != nil {
		t.Fatal(err)
	}
	testPlan(follow("afterRewind"), true)
	if err := s.Move(ctx, "root", "/other"); err != nil {
		t.Fatal(err)
	}
	testPlan(follow("afterMove"), true)
	end := follow("end")
	end.Permission = policy.Default
	testPlan(end, false)
	if err := s.Configure(ctx, "root", "unsupported", ""); err != nil {
		t.Fatal(err)
	}
	testPlan(follow("normal"), false)
}

func TestQueueCannotLeavePlanning(t *testing.T) {
	s := open(t, newStore(t), nil)
	s.Agents = planningDriver{func(ctx context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
		if r.Key != "root" && !r.Plan {
			t.Fatal("silently left plan mode")
		}
		return agent.Result{Text: "ok"}, nil
	}}
	send(t, s, first("root"))
	add := func(key string, plan bool, p policy.Permission, ok bool) {
		t.Helper()
		c := follow(key)
		c.Permission = p
		c.Plan = plan
		if _, err := s.Enqueue(t.Context(), c, "S"); (err == nil) != ok {
			t.Fatal(c, err)
		}
	}
	add("ask", true, "", true)
	add("break", false, policy.Default, true)
	add("more", false, "", true)
	if v := runNext(t, s, "S", "ask"); !v.Plan {
		t.Fatal(v)
	}
	if _, err := s.RunNext(t.Context(), "root", "S", agent.Hooks{}); err == nil {
		t.Fatal("queue changed mode")
	}
	add("leave", false, policy.Auto, false)
	changeQueue(t, s, "S", "cancel", "break", "")
	add("next", false, "", true)
	for _, key := range []string{"more", "next"} {
		if v := runNext(t, s, "S", key); !v.Plan {
			t.Fatal(v)
		}
	}
}
