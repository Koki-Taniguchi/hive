package terminal

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func planClient(t *testing.T, api fakeAPI, input string, cmd string) (int, string, string) {
	t.Helper()
	var out, log strings.Builder
	c := Client{Projects: fixtureProjects{}, API: api, Capabilities: func(name string) agent.Capabilities {
		return agent.Capabilities{Plan: name == "codex" || name == "other" || name == "claude"}
	}, Interactive: true, In: strings.NewReader(input), Out: &out, Err: &log}
	code := c.Run(t.Context(), strings.Fields(cmd))
	return code, out.String(), log.String()
}

func TestPlanSelectionAndResume(t *testing.T) {
	dir := testProject
	selected := domain.Thread{ID: "root", Target: policy.Target{Provider: "codex"}, Project: dir, Plan: true}
	var subs []usecase.Submit
	api := fakeAPI(func(ctx context.Context, q host.Request, _ host.Events) (host.Response, error) {
		switch q.Op {
		case host.List:
			return host.Response{Threads: []domain.Thread{selected}}, nil
		case host.Context:
			return host.Response{Timeline: &usecase.Timeline{Thread: selected}}, nil
		case host.Status:
			current := selected
			current.ID = q.Thread
			return host.Response{Status: &usecase.ThreadStatus{Thread: current}}, nil
		case host.Usage:
			return host.Response{}, nil
		case host.Send, host.Enqueue:
			s := q.Submit
			subs = append(subs, s)
			if q.Op == host.Enqueue {
				return queuedFor(q), nil
			}
			if q.Detach {
				return host.Response{Accepted: &domain.Effect{Thread: s.Thread, Key: s.Key}}, nil
			}
			return answerFor(q, domain.Turn{Plan: s.Plan, At: policy.Anchor{Target: policy.Target{Provider: s.Provider}}, Status: domain.Completed}), nil
		}
		t.Fatal(q)
		return host.Response{}, nil
	})
	for _, cmd := range []string{"--provider pi --permission-mode plan -p x", "-r root --provider agy -p x", "--permission-mode plan --permission-mode auto -p x", "thread start --permission-mode plan --permission-mode plan x"} {
		if n, _, _ := planClient(t, api, "", cmd); n == 0 || len(subs) != 0 {
			t.Fatal(cmd)
		}
	}
	for _, cmd := range []string{"--provider other --permission-mode plan -p x", "-r root -p next", "--permission-mode=plan start", "thread start --permission-mode plan x", "queue add --permission-mode plan root x"} {
		if n, _, log := planClient(t, api, "/exit\n", cmd); n != 0 || !subs[len(subs)-1].Plan || subs[len(subs)-1].Permission != "" {
			t.Fatal(cmd, log, subs)
		}
	}
	subs = nil
	lines := []string{"/help", "/permissions bypassPermissions", "/plan", "/permissions", "/plan @pi inspect", "/model pi", "question", "/model claude", "/queue add wait", "/fork child", "/fork", "child2", "/bg background", "/status", "after", "/permissions default", "now", "/resume root", "restored", "/clear", "fresh", "/new agy", "/permissions bypassPermissions", "/plan forbidden", "/new claude", "/plan ask", "/exit", ""}
	n, out, log := planClient(t, api, strings.Join(lines, "\n"), "")
	if n != 0 || strings.Count(log, usecase.ErrPlanUnavailable.Error()) != 2 || !strings.Contains(out, "/plan [text]") || !strings.Contains(out, "Exited plan mode") || !strings.Contains(out, "plan mode") || !strings.Contains(out, "claude plan") {
		t.Fatal(n, out, log)
	}
	want := []string{"@pi inspect", "question", "wait", "child", "child2", "background", "after", "now", "restored", "fresh", "ask"}
	if len(subs) != len(want) {
		t.Fatal(subs)
	}
	for i, text := range want {
		q := subs[i]
		plan := text != "now" && text != "fresh"
		if q.Text != text || q.Plan != plan || q.Delegate || plan && q.Permission != "" || !plan && q.Permission != policy.Default || i <= 1 && q.Provider != "codex" || i >= 2 && i < 8 && q.Provider != "claude" {
			t.Fatal(text, q)
		}
	}
	if n, out, _ := planClient(t, api, "/help\n/exit\n", "--provider pi"); n != 0 || strings.Contains(out, "/plan [本文]") {
		t.Fatal(out)
	}
	if n, out, _ := planClient(t, api, "1\n/exit\n", "-r"); n != 0 || !strings.Contains(out, "codex plan") {
		t.Fatal(out)
	}
}

func TestPlanSubmissionNeverReadsAnUnrelatedRun(t *testing.T) {
	calls := 0
	api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		calls++
		if q.Op != host.Send || !q.Submit.Plan || q.Submit.Text != "inspect" {
			t.Fatal(q)
		}
		return answerFor(q, domain.Turn{Status: domain.Completed, Plan: true}), nil
	})
	code, _, log := planClient(t, api, "/plan inspect\n/exit\n", "")
	if code != 0 || calls != 1 || strings.Contains(log, "通常の実行には") {
		t.Fatal(calls, code, log)
	}
}

func TestSteeringInPlanMustTargetTheActivePlan(t *testing.T) {
	dir := testProject
	thread := domain.Thread{ID: "root", Project: dir, Target: policy.Target{Provider: "codex"}}
	count, calls := 0, 0
	api := fakeAPI(func(ctx context.Context, q host.Request, _ host.Events) (host.Response, error) {
		switch q.Op {
		case host.List:
			return host.Response{Threads: []domain.Thread{thread}}, nil
		case host.Context:
			return host.Response{Timeline: &usecase.Timeline{Thread: thread}}, nil
		case host.Status:
			count++
			if count == 1 {
				return host.Response{}, errors.New("busy")
			}
			if count == 2 {
				return host.Response{}, nil
			}
			current := thread
			current.Active = "now"
			current.Plan = count > 3
			return host.Response{Status: &usecase.ThreadStatus{Thread: current, CanSteer: true}}, nil
		case host.Steer:
			calls++
			if q.Submit.Text != "safe" {
				t.Fatal(q)
			}
			return steeredFor(q), nil
		}
		t.Fatal(q)
		return host.Response{}, nil
	})
	n, out, log := planClient(t, api, "/plan\n/steer now a\n/steer now b\n/steer now c\n/steer old d\n/busy steer\nsafe\n/exit\n", "-c")
	if n != 0 || calls != 1 || strings.Count(log, "cannot steer a normal run") != 4 {
		t.Fatal(n, out, log)
	}
}
