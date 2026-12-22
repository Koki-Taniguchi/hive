package usecase_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestLargeReplyResumesFromHivesFullCopy(t *testing.T) {
	ctx := t.Context()
	fixture := newStore(t)
	reply := "BEGIN" + strings.Repeat("応答<>", 5000) + "END"
	firstCall := open(t, fixture, func(context.Context, agent.Request, agent.Hooks) (agent.Result, error) {
		return agent.Result{Text: reply}, nil
	})
	send(t, firstCall, first("large"))
	calls := 0
	next := temporaryDriver{func(ctx context.Context, r agent.Request, _ agent.Hooks) (agent.Result, error) {
		calls++
		if !r.Ephemeral || r.Prompt != "summarize" || r.ResumeID != "" || !strings.Contains(r.Context, "BEGIN") || !strings.Contains(r.Context, "END") || !strings.Contains(r.Context, "omitted_bytes") || len(r.Context) > 1024 {
			t.Fatal(r.Context)
		}
		return agent.Result{Text: "ok"}, nil
	}}
	s := open(t, fixture, next.runFunc)
	s.Agents = next
	q := usecase.Submit{Thread: "large", Key: "new", Provider: "claude", HistoryBudget: 1024, Text: "summarize"}
	for _, replay := range []bool{false, true} {
		v := send(t, s, q)
		if v.Replayed != replay || v.Turn.Omitted != 1 || !v.Turn.Excerpt || calls != 1 {
			t.Fatal(calls, v.Turn.Omitted, v.Turn.Excerpt)
		}
	}
	line, err := s.Context(ctx, "large")
	if err != nil || len(line.Turns) != 2 || line.Turns[0].Reply.Text != reply || !line.Turns[1].Excerpt {
		t.Fatal(err)
	}
}

func TestToolSummariesSurviveProviderSwitchAndExcerpts(t *testing.T) {
	for _, size := range []int{16, 20000} {
		fixture := newStore(t)
		s := open(t, fixture, func(_ context.Context, r agent.Request, _ agent.Hooks) (agent.Result, error) {
			var tr activity.Trace
			tr.Start("private-id", activity.Command, "secret command")
			tr.End("private-id", "", activity.Failed, new(12), "", "secret error")
			tr.Start("edit", activity.Edit, "secret path")
			return agent.Result{Text: strings.Repeat("a", size), Activity: tr.Close()}, nil
		})
		m := first("native")
		m.Provider = "codex"
		send(t, s, m)
		next := temporaryDriver{func(ctx context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
			if len(r.Context) > 1024 || strings.Contains(r.Instructions+r.Prompt, "command") || strings.Contains(r.Context, "latest_activity") != (size > 1024) {
				t.Fatal(r.Context)
			}
			page, err := s.CallTool(ctx, r.Grant, "thread_read", agent.ToolInput{})
			if err != nil {
				t.Fatal(err)
			}
			b, _ := json.Marshal(page)
			for _, body := range []string{string(b), r.Context} {
				for _, want := range []string{`"command":1`, `"failed":1`, `"interrupted":1`, `"last_command_exit":12`, `"last_problem_kind":"edit"`} {
					if !strings.Contains(body, want) {
						t.Fatal(want, body)
					}
				}
				if strings.Contains(body, "private-id") || strings.Contains(body, "secret") {
					t.Fatal(body)
				}
			}
			return agent.Result{}, nil
		}}
		client := open(t, fixture, next.runFunc)
		client.Agents = next
		v := send(t, client, usecase.Submit{Key: "replay", Thread: "native", Provider: "claude", MCP: true, HistoryBudget: 1024, Text: "go on"})
		if v.Turn.Excerpt != (size > 1024) {
			t.Fatal(v)
		}
	}
}
