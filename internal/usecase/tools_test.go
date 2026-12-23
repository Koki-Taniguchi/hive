package usecase_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/history"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestAutomaticMemoryAcrossAgents(t *testing.T) {
	ctx, fixture := t.Context(), newStore(t)
	client := open(t, fixture, nil)
	denied := func(g agent.Grant) {
		t.Helper()
		if _, err := client.CallTool(ctx, g, "memory_search", agent.ToolInput{}); !errors.Is(err, usecase.ErrToolDenied) {
			t.Fatal(err)
		}
	}
	var last agent.Grant
	f := func(ctx context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
		if r.Key == "private" || r.Key == "disabled" {
			if r.Grant.Secret != "" || strings.Contains(r.Context, "chosen") || r.Prompt != "ask" {
				t.Fatal(r)
			}
			return agent.Result{}, nil
		}
		if r.Grant.Secret == "" || r.Grant.Run != r.Key || !strings.Contains(r.Instructions, "memory_write") {
			t.Fatal("missing project memory")
		}
		denied(last)
		last = r.Grant
		got, err := client.CallTool(ctx, last, "memory_search", agent.ToolInput{})
		if err != nil {
			t.Fatal(err)
		}
		m := got.(usecase.MemoryIndex)
		switch r.Key {
		case "first":
			if m.Revision != 1 || m.Limit != domain.ProjectMemoryLimit {
				t.Fatal(m)
			}
			v := agent.ToolInput{Name: "format", Text: "chosen", Revision: &m.Revision}
			if _, err = client.CallTool(ctx, last, "memory_write", v); err != nil {
				t.Fatal(err)
			}
			if _, err = client.CallTool(ctx, last, "memory_write", v); !errors.Is(err, domain.ErrMemoryChanged) {
				t.Fatal(err)
			}
		case "next":
			stored, err := client.Notes(ctx, "/project")
			if err != nil || !strings.Contains(r.Context, "chosen") || m.Names["format"] != len("chosen") || stored.Notes["format"] != "chosen" || stored.Authors["format"].Provider != "a" || stored.Authors["format"].Thread != "first" || stored.Authors["format"].Run != "first" || r.ResumeID != "" {
				t.Fatal(r.Context, m, stored, err)
			}
			if _, err := inject(client, "memory", 1).ToolAccess(ctx, last); !errors.Is(err, errStorage) {
				t.Fatal(err)
			}
			for _, on := range []bool{false, true, false} {
				if err := client.SetAutomatic(ctx, "/project", on); err != nil {
					t.Fatal(err)
				}
				denied(last)
			}
		}
		return agent.Result{Session: "native"}, nil
	}
	s := open(t, fixture, f)
	if err := s.SetAutomatic(ctx, domain.GlobalMemory, true); err == nil {
		t.Fatal("automatic global access")
	}
	if err := inject(s, "memory", 1).SetAutomatic(ctx, "/project", true); !errors.Is(err, errStorage) {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.SetAutomatic(ctx, "/project", true); err != nil {
			t.Fatal(err)
		}
	}
	firstTurn := send(t, s, first("first")).Turn
	if firstTurn.Prompt != "alpha" || firstTurn.GrantHash != "" {
		t.Fatal(firstTurn)
	}
	denied(last)
	stored := fixture.Records(t)
	if strings.Contains(stored, last.Secret) {
		t.Fatal("grant leaked to committed data")
	}
	send(t, s, usecase.Submit{Thread: "first", Key: "private", Text: "ask", SkipMemory: true})
	next := open(t, fixture, f)
	c := usecase.Submit{Thread: "first", Key: "next", Text: "ask", Provider: "b"}
	if send(t, next, c).Turn.Route != policy.Handoff {
		t.Fatal("did not hand off")
	}
	c.Key = "disabled"
	send(t, next, c)
	if err := s.ChangeNote(ctx, "/project", "", nil, nil, true); err != nil {
		t.Fatal(err)
	}
	if m, err := client.Notes(ctx, "/project"); err != nil || len(m.Notes) != 0 || m.AutoSince != 0 {
		t.Fatal(m, err)
	}
}

func TestSubmitRejectsContradictoryToolAccess(t *testing.T) {
	ctx := t.Context()
	s := new(usecase.Service)
	for _, c := range []usecase.Submit{{ReadThreads: true}, {WriteMemory: true}, {MCP: true, WriteMemory: true}, {SkipMemory: true, IncludeMemory: true}} {
		c.Key, c.Text, c.Project = "invalid", "ask", "/project"
		if _, err := s.Send(ctx, c, agent.Hooks{}); err == nil {
			t.Fatal(c)
		}
	}
}

func TestEscapedMemoryCannotBlockAutomaticProject(t *testing.T) {
	ctx := t.Context()
	fixture := newStore(t)
	client := open(t, fixture, nil)
	body := strings.Repeat("<", 8191)
	s := open(t, fixture, func(_ context.Context, r agent.Request, _ agent.Hooks) (agent.Result, error) {
		if r.Context != `{"project_note_index":{"total":1,"names":["x"]}}` || r.Grant.Secret == "" {
			t.Fatal("expected on-demand index", r.Context)
		}
		got, err := client.CallTool(ctx, r.Grant, "memory_read", agent.ToolInput{Name: "x"})
		if err != nil || got.(usecase.MemoryView).Notes["x"] != body || !strings.Contains(r.Instructions, "memory_read") {
			t.Fatal("cannot load deferred text", err)
		}
		return agent.Result{}, nil
	})
	if err := s.EditNote(ctx, "/project", "x", &body); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAutomatic(ctx, "/project", true); err != nil {
		t.Fatal(err)
	}
	if v := send(t, s, first("read")); v.Turn.DeferredNotes != 1 {
		t.Fatal(v)
	}
	explicit := first("explicit")
	explicit.IncludeMemory, explicit.HistoryBudget = true, 16_000
	if _, err := s.Send(ctx, explicit, agent.Hooks{}); !errors.Is(err, history.ErrBudget) {
		t.Fatal(err)
	}
}

func TestGrantCannotOutliveDispatchLock(t *testing.T) {
	var g agent.Grant
	s := open(t, newStore(t), func(_ context.Context, r agent.Request, _ agent.Hooks) (agent.Result, error) {
		g = r.Grant
		return agent.Result{}, nil
	})
	c := first("stuck")
	c.MCP = true
	if _, err := inject(s, "retire", 1).Send(t.Context(), c, agent.Hooks{}); !errors.Is(err, errStorage) {
		t.Fatal(err)
	}
	if g.Secret == "" {
		t.Fatal("missing grant")
	}
	if _, err := s.ToolAccess(t.Context(), g); !errors.Is(err, usecase.ErrToolDenied) {
		t.Fatal(err)
	}
	if err := s.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
}
