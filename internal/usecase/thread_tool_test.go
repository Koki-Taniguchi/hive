package usecase_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/catalog"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func threadTools(t *testing.T) (*usecase.Service, agent.Grant) {
	t.Helper()
	s, g := toolService(t, policy.Tools{Enabled: true, Threads: true})
	hidden := domain.Thread{ID: "archived", Project: "/project", Epoch: 1}
	hidden.Layout.Section = catalog.Archived
	saveThread(t, s, hidden)
	saveThread(t, s, domain.Thread{ID: "neighbor", Project: "/other", Epoch: 1})
	saveThread(t, s, domain.Thread{ID: "other", Project: "/project", Head: 1, Epoch: 2, Title: "obsolete title"})
	return s, g
}

func TestThreadListSharesOnlyVisibleTitlesAndRunningState(t *testing.T) {
	s, g := threadTools(t)
	v, err := s.CallTool(t.Context(), g, "thread_list", agent.ToolInput{})
	rows, ok := v.([]map[string]any)
	if err != nil || !ok || len(rows) != 2 {
		t.Fatal(v, err)
	}
	got := map[string]map[string]any{}
	for _, row := range rows {
		got[row["id"].(string)] = row
	}
	want := map[string]map[string]any{
		"root":  {"id": "root", "running": true, "title": "current work"},
		"other": {"id": "other", "running": false},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
}

func TestReadOnlyVisibleTurnsFromOtherThread(t *testing.T) {
	ctx := t.Context()
	s, g := threadTools(t)
	err := s.Tx.RunWritable(ctx, func(w tx.WritableTx) error {
		for i, name := range []string{"obsolete", "visible"} {
			v := domain.Turn{Key: name, Prompt: name, At: policy.Anchor{Project: "/project", Thread: "other", Epoch: uint64(i + 1)}, Status: domain.Completed}
			v.Reply = agent.Result{Text: strings.Repeat("試", 3000), Session: "native-id"}
			if err := s.Conversation.SaveTurn(ctx, w, v); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	v, err := s.CallTool(ctx, g, "thread_read", agent.ToolInput{Thread: "other"})
	data, marshalErr := json.Marshal(v)
	if err != nil || marshalErr != nil || strings.Contains(string(data), "native-id") || strings.Contains(string(data), "obsolete") || !strings.Contains(string(data), "visible") || !strings.Contains(string(data), "…") {
		t.Fatal("unexpected page", err, marshalErr)
	}
	for _, id := range []string{"absent", "archived", "neighbor"} {
		if v, err := s.CallTool(ctx, g, "thread_read", agent.ToolInput{Thread: id}); v != nil || !errors.Is(err, usecase.ErrToolDenied) {
			t.Fatal(id, v, err)
		}
	}
	if v, err := inject(s, "missingThread", 1).CallTool(ctx, g, "thread_read", agent.ToolInput{}); v != nil || !errors.Is(err, usecase.ErrToolDenied) {
		t.Fatal(v, err)
	}
}

func TestToolGrantWithoutExtraScopes(t *testing.T) {
	s, g := toolService(t, policy.Tools{Enabled: true})
	saveThread(t, s, domain.Thread{ID: "other", Project: "/project", Epoch: 1})
	ctx := t.Context()
	if v, err := s.CallTool(ctx, g, "thread_read", agent.ToolInput{}); err != nil || v == nil {
		t.Fatal(v, err)
	}
	s.Relay = func(context.Context, agent.ToolInput) (agent.Child, error) {
		t.Fatal("ungranted delegation")
		return agent.Child{}, nil
	}
	for _, tc := range []struct {
		name  string
		input agent.ToolInput
	}{
		{"thread_list", agent.ToolInput{}},
		{"thread_read", agent.ToolInput{Thread: "other"}},
		{"thread_read", agent.ToolInput{Offset: -1}},
		{"memory_search", agent.ToolInput{}},
		{"memory_read", agent.ToolInput{Scope: "global"}},
		{"memory_read", agent.ToolInput{Scope: "foreign"}},
		{"delegate_task", agent.ToolInput{Target: "pi", Task: "run"}},
		{"unknown", agent.ToolInput{}},
	} {
		if v, err := s.CallTool(ctx, g, tc.name, tc.input); v != nil || !errors.Is(err, usecase.ErrToolDenied) {
			t.Fatal(tc, v, err)
		}
	}
}

func TestToolCallsFailClosedOnStorageError(t *testing.T) {
	s, g := toolService(t, policy.Tools{Enabled: true, Threads: true, Project: true, Write: true})
	for _, tc := range []struct {
		method string
		n      int
		tool   string
	}{
		{"lock", 1, "thread_read"}, {"turn", 1, "thread_read"}, {"find", 1, "thread_read"},
		{"turn", 2, "thread_read"}, {"turn", 2, "memory_write"},
		{"thread", 1, "thread_read"}, {"threads", 1, "thread_list"},
		{"history", 1, "thread_read"}, {"memory", 1, "memory_search"},
	} {
		if v, err := inject(s, tc.method, tc.n).CallTool(t.Context(), g, tc.tool, agent.ToolInput{}); v != nil || !errors.Is(err, errStorage) {
			t.Fatal(tc, v, err)
		}
	}
	if _, err := inject(s, "retired", 1).ToolAccess(t.Context(), g); !errors.Is(err, usecase.ErrToolDenied) {
		t.Fatal(err)
	}
}

func TestOnlyTheHandoffIncludesCommandsAndNeitherIncludesThoughts(t *testing.T) {
	fixture := newStore(t)
	var handoffContext string
	var readPageJSON []byte
	var s *usecase.Service
	s = open(t, fixture, func(run context.Context, r agent.Request, _ agent.Hooks) (agent.Result, error) {
		if r.Key == "turn-1" {
			return agent.Result{
				Text: "first reply",
				Activity: activity.Log{
					Items:    []activity.Item{{Number: 1, Kind: activity.Command, State: activity.Completed, ExitCode: new(0)}},
					Headings: map[int]activity.Heading{1: {Tool: "Bash", Subject: "git status"}},
					Scripts:  map[int]string{1: "command-script --flag"},
					Thoughts: []activity.Thought{{After: 0, Text: "secret-reasoning-thought"}},
					Clipped:  true,
				},
			}, nil
		}
		handoffContext = r.Context
		page, err := s.CallTool(run, r.Grant, "thread_read", agent.ToolInput{})
		if err != nil {
			t.Fatal(err)
		}
		readPageJSON, err = json.Marshal(page)
		if err != nil {
			t.Fatal(err)
		}
		return agent.Result{Text: "second reply"}, nil
	})

	start := first("turn-1")
	start.Text = "run check"
	send(t, s, start)

	next := usecase.Submit{Key: "turn-2", Thread: "turn-1", Text: "follow up", ForceHandoff: true, MCP: true}
	send(t, s, next)

	if !strings.Contains(handoffContext, `"run":"command-script --flag"`) || strings.Contains(string(readPageJSON), "command-script") {
		t.Fatal(handoffContext, string(readPageJSON))
	}
	for label, payload := range map[string]string{"handoff": handoffContext, "thread_read": string(readPageJSON)} {
		if !strings.Contains(payload, "first reply") {
			t.Fatalf("%s missing expected reply: %s", label, payload)
		}
		for _, forbidden := range []string{"secret-reasoning-thought", `"scripts"`, `"thoughts"`, `"clipped"`, "git status"} {
			if strings.Contains(payload, forbidden) {
				t.Fatalf("%s exposed %q: %s", label, forbidden, payload)
			}
		}
	}
}
