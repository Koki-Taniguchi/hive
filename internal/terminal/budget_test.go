package terminal

import (
	"context"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestPortableHistoryBudget(t *testing.T) {
	for _, s := range []string{"--history-budget", "--history-budget=", "--history-budget xx", "--history-budget -2", "--history-budget 0", "--history-budget 1023", "--history-budget 64001", "--history-budget 16000 --history-budget=16000"} {
		if _, err := parseLaunch(fixtureProjects{}, strings.Fields(s)); err == nil {
			t.Fatal(s)
		}
	}
	enabled, err := parseLaunch(fixtureProjects{}, []string{"--mcp", "-c", "-p", "text"})
	if err != nil || !enabled.request().Submit.MCP || enabled.request().Submit.ReadThreads {
		t.Fatal(enabled, err)
	}
	for line, want := range map[string]int{"-c --history-budget 1024 -p text": 1024, "resume --history-budget=64000 title -p text": 64000, "--history-budget=8192 --fork-session -r name -p ask": 8192, "-p text": 0} {
		l, err := parseLaunch(fixtureProjects{}, strings.Fields(line))
		if err != nil || l.request().Submit.HistoryBudget != want {
			t.Fatal(line, err)
		}
	}
}
func TestBudgetAppliesToEveryNewSubmission(t *testing.T) {
	dir := testProject
	th := domain.Thread{ID: "a", Project: dir, Target: policy.Target{Provider: "pi"}}
	runs := 0
	api := fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
		switch q.Op {
		case host.List:
			return host.Response{Threads: []domain.Thread{th}}, nil
		case host.Context:
			return host.Response{Timeline: &usecase.Timeline{Thread: th}}, nil
		case host.Status:
			return host.Response{Status: &usecase.ThreadStatus{Thread: th}}, nil
		case host.Usage:
			return host.Response{}, nil
		case host.Steer:
			if q.Submit.HistoryBudget != 0 {
				t.Fatal("steering cannot change history")
			}
			return steeredFor(q), nil
		case host.Send, host.Enqueue:
			if q.Submit.HistoryBudget != 32000 || !q.Submit.MCP {
				t.Fatal(q)
			}
			runs++
			if q.Op == host.Enqueue {
				return queuedFor(q), nil
			}
			return answerFor(q, domain.Turn{Status: domain.Completed, At: policy.Anchor{Target: th.Target}}), nil
		}
		t.Fatal(q)
		return host.Response{}, nil
	})
	code, out, log := client(t, api, "/status\n/steer req later\n/queue add second\n/fork try\nlater\n/clear\nagain\n/exit\n", true, "--history-budget", "32000", "--mcp", "-c", "first")
	if code != 0 || runs != 5 || !strings.Contains(out, "History budget  32000 bytes") {
		t.Fatal(code, runs, out, log)
	}
}

func TestCompactRequiresOpenConversation(t *testing.T) {
	n := 0
	var current string
	api := fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
		switch q.Op {
		case host.Send:
			current = q.Submit.Key
			return answerFor(q, domain.Turn{Status: domain.Completed}), nil
		case host.Compact:
			if current == "" || q.Thread != current {
				t.Fatal(q)
			}
			n++
			return host.Response{Compacted: 1}, nil
		}
		t.Fatal(q)
		return host.Response{}, nil
	})
	code, out, log := client(t, api, "/compact\nask\n/compact now\n/compact\n/fork\n/compact\n/exit\n", true)
	if code != 0 || n != 1 || !strings.Contains(out, "1 prior turns") || strings.Count(log, "/compact") != 3 {
		t.Fatal(code, out, log, n)
	}
	if code, out, log := client(t, api, "", false, "thread", "compact", "--json", current); code != 0 || strings.TrimSpace(out) != `{"compacted":1}` {
		t.Fatal(code, out, log)
	}
}
