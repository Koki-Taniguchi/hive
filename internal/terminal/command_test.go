package terminal

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func parse(in io.Reader, args []string) (host.Request, bool, error) {
	return parseCommand(fixtureProjects{}, in, args, new(clientOptions))
}

type fakeAPI func(context.Context, host.Request, host.Events) (host.Response, error)

func (f fakeAPI) Call(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
	return f(ctx, q, h)
}
func client(t *testing.T, api fakeAPI, input string, interactive bool, args ...string) (int, string, string) {
	t.Helper()
	var out, logs bytes.Buffer
	c := Client{Projects: fixtureProjects{}, API: api, Interactive: interactive, In: strings.NewReader(input), Out: &out, Err: &logs}
	n := c.Run(t.Context(), args)
	return n, out.String(), logs.String()
}
func TestCommands(t *testing.T) {
	dir, real := "/link", testProject
	q, machine, err := parse(strings.NewReader("ひとつ\nふたつ\n"), []string{"thread", "start", "--provider", "pi", "--json", "--request-id", "alpha", "--model", "model", "--memory", "--history-budget", "2000", "--handoff", "--detach", dir, "-"})
	want := usecase.Submit{Key: "alpha", Provider: "pi", Model: "model", Text: "ひとつ\nふたつ\n", Project: real, IncludeMemory: true, ForceHandoff: true, HistoryBudget: 2000}
	if err != nil || !machine || q.Op != host.Send || !q.Detach || q.Submit != want {
		t.Fatal(q, machine, err)
	}
	for _, tt := range []struct {
		args string
		op   host.Op
		id   string
	}{
		{"thread list", host.List, ""}, {"thread show f", host.Show, "f"}, {"thread configure --model x y", host.Configure, "y"},
		{"thread clear f", host.Clear, "f"}, {"thread stop f k", host.Stop, "f"}, {"usage t", host.Usage, "t"}, {"usage", host.Usage, ""},
		{"memory list", host.Notes, ""}, {"memory set a b", host.EditNote, ""}, {"memory remove a", host.EditNote, ""},
	} {
		q, _, err := parse(strings.NewReader(""), strings.Fields(tt.args))
		if err != nil || q.Op != tt.op || q.Thread != tt.id {
			t.Fatal(tt.args, q, err)
		}
	}
	for _, bad := range []string{"thread", "thread delete", "thread stop f", "thread send f", "thread list extra", "memory remove", "memory set a", "thread start --unknown", "usage a b", "thread show --detach x", "memory list --provider pi"} {
		if _, _, err := parse(strings.NewReader(""), strings.Fields(bad)); err == nil {
			t.Fatal("invalid command", bad)
		}
	}
}

func TestMachineAndHumanOutput(t *testing.T) {
	for _, tc := range []struct {
		status domain.Status
		exit   int
	}{{domain.Completed, 0}, {domain.Failed, 1}, {domain.Interrupted, 130}} {
		for _, machine := range []bool{true, false} {
			args := []string{"thread", "send"}
			if machine {
				args = append(args, "--json")
			}
			args = append(args, "abc", "query")
			api := fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
				if q.Submit.Thread != "abc" || len(q.Submit.Key) != 32 || q.Submit.Text != "query" || h.Confirm != nil {
					t.Fatal(q, h)
				}
				if h.Started != nil {
					h.Started("abc", q.Submit.Key)
				}
				if h.Text != nil {
					h.Text("ok\x1b")
					h.Text("]52;\a")
				}
				return answerFor(q, domain.Turn{Status: tc.status, Reply: agent.Result{Text: "ok\x1b]52;\a"}}), nil
			})
			n, out, errout := client(t, api, "yes\n", true, args...)
			if n != tc.exit || strings.ContainsAny(out+errout, "\x1b\a") || strings.Count(out, "ok") != 1 {
				t.Fatal(n, out, errout)
			}
			if machine && (!json.Valid([]byte(out)) || errout != "") {
				t.Fatal(out, errout)
			}
		}
	}
	api := fakeAPI(func(ctx context.Context, q host.Request, e host.Events) (host.Response, error) {
		return host.Response{}, errors.New("error\x1b")
	})
	code, _, logs := client(t, api, "", false, "thread", "list", "--json")
	if code != 1 || !json.Valid([]byte(logs)) {
		t.Fatal(code, logs)
	}
}

func TestInteractiveSwitchAndConsent(t *testing.T) {
	dir := "/link"
	var sent []usecase.Submit
	selected := domain.Thread{ID: "old", Project: "/other", Target: policy.Target{Provider: "pi"}}
	selected.Project = testProject
	var answers []bool
	api := fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
		switch q.Op {
		case host.List:
			return host.Response{Threads: []domain.Thread{selected}}, nil
		case host.Context:
			return host.Response{Timeline: &usecase.Timeline{Thread: selected}}, nil
		case host.Send:
			sent = append(sent, q.Submit)
			answers = append(answers, h.Confirm(ctx, agent.Approval{Run: q.Submit.Key, Action: "run\x1b\n", Details: "ls"}).Allow)
			return answerFor(q, domain.Turn{At: policy.Anchor{Target: policy.Target{Provider: q.Submit.Provider}}, Status: domain.Completed}), nil
		}
		return host.Response{}, nil
	})
	input := "/new codex\n/memory on\nfirst\nyes\n/resume old\n//literal\nno\n/quit\n"
	code, out, logs := client(t, api, input, true, dir)
	if code != 0 || len(sent) != 2 || !sent[0].IncludeMemory || sent[0].Project == "" || sent[1].IncludeMemory || sent[1].Provider != "pi" || sent[1].Thread != "old" || sent[1].Text != "/literal" {
		t.Fatal(sent, out, logs)
	}
	if !answers[0] || answers[1] || strings.Contains(logs, "\x1b") {
		t.Fatal(answers, logs)
	}
}

func TestDisplayUnknownDoesNotMeanZero(t *testing.T) {
	var out bytes.Buffer
	now := time.Unix(150, 0)
	zero := int64(0)
	renderUsage(&out, usecase.Observation{Ended: now.Add(time.Hour), LimitsAt: now, Usage: agent.Usage{Tokens: &zero, Limits: []agent.Quota{{Name: "week", UsedPercent: 32, ResetsAt: &now}}}}, now)
	for _, want := range []string{"turn 0", "session ?", "context ?/?", "left 68.0%", "quota fetched"} {
		if !strings.Contains(out.String(), want) {
			t.Fatal(out.String())
		}
	}
	if got := Safe("x\x00\x9b\x1b\r\u202e\t\n"); got != "x�����\t\n" {
		t.Fatalf("%q", got)
	}
}
