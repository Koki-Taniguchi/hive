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

func TestDialogueHelpStopsBeforeAnotherRead(t *testing.T) {
	for _, exit := range []string{"/exit", "/quit"} {
		var out, log strings.Builder
		c := Client{Out: &out, Err: &log}
		err := c.repl(t.Context(), launch{dir: testProject}, answers(t, " \t ", "/help", exit))
		if err != nil || !strings.HasPrefix(out.String(), "hive  /project  (/help for commands)\n[new codex] › [new codex] › ") || !strings.Contains(out.String(), "/compact") || strings.Contains(out.String(), "/threads") || log.Len() != 0 {
			t.Fatal(exit, err, out.String(), log.String())
		}
	}
}

func TestResumeUsesCompletionObservedAfterTheList(t *testing.T) {
	th, reply := selectedRun()
	after, err := th.Finish(reply, reply.Ended)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		calls++
		switch q.Op {
		case host.List:
			return host.Response{Threads: []domain.Thread{th}}, nil
		case host.Context:
			return host.Response{Timeline: &usecase.Timeline{Thread: after.Thread, Turns: []domain.Turn{reply}}}, nil
		case host.Send:
			if q.Submit.Thread != th.ID || q.Submit.ExpectedPermission != policy.Default || q.Submit.Permission != "" {
				t.Fatal(q.Submit)
			}
			return answerFor(q, displayedTurn()), nil
		}
		t.Fatal(q)
		return host.Response{}, nil
	})
	code, _, log := client(t, api, "another\n/exit\n", true, "--continue")
	if code != 0 || calls != 3 {
		t.Fatal(code, log, calls)
	}
}

func TestDirectForkDropsParentPermissionOverride(t *testing.T) {
	th := domain.Thread{ID: "t", Project: testProject, Target: policy.Target{Provider: "codex"}}
	var out, log strings.Builder
	sends := 0
	c := Client{Out: &out, Err: &log, API: fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		switch q.Op {
		case host.Context:
			return host.Response{Timeline: &usecase.Timeline{Thread: th}}, nil
		case host.Send:
			sends++
			if q.Submit.Parent != "t" || q.Submit.Permission != "" || q.Submit.ExpectedPermission != "" || q.Submit.Text != "child" {
				t.Fatal(q.Submit)
			}
			return answerFor(q, displayedTurn()), nil
		}
		t.Fatal(q)
		return host.Response{}, nil
	})}
	if err := c.repl(t.Context(), launch{resume: true, selected: th, dir: testProject}, answers(t, "/permissions auto", "/fork child", "/exit")); err != nil || sends != 1 || strings.Contains(log.String(), "hive:") {
		t.Fatal(err, sends, log.String())
	}
}

func TestStatusAndUsageRenderAsTextWithTheCurrentScope(t *testing.T) {
	th := domain.Thread{ID: "t", Project: testProject, Target: policy.Target{Provider: "codex"}}
	calls := 0
	api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		calls++
		switch q.Op {
		case host.List:
			return host.Response{Threads: []domain.Thread{th}}, nil
		case host.Context:
			return host.Response{Timeline: &usecase.Timeline{Thread: th}}, nil
		case host.Status:
			if q.Thread != th.ID {
				t.Fatal(q)
			}
			return host.Response{Status: &usecase.ThreadStatus{Thread: th}}, nil
		case host.Usage:
			if q.Thread != "t" {
				t.Fatal(q)
			}
			return host.Response{}, nil
		}
		t.Fatal(q)
		return host.Response{}, nil
	})
	n, out, log := client(t, api, "/status\n/usage bad\n/exit\n", true, "-c")
	if n != 0 || calls != 4 || !strings.Contains(out, "No usage records yet") || !strings.Contains(log, "/usage --refresh [--provider NAME | --all]") {
		t.Fatal(n, calls, out, log)
	}
}

func TestLocalModeChangesAndFailureDiagnostics(t *testing.T) {
	var out, log strings.Builder
	c := Client{Out: &out, Err: &log, Capabilities: func(string) agent.Capabilities { return agent.Capabilities{Plan: true} }, API: fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		switch q.Op {
		case host.Usage:
			return host.Response{}, nil
		case host.List:
			return host.Response{}, errors.New("list\x1b")
		case host.Status:
			return host.Response{}, errors.New("status\x1b")
		}
		t.Fatal(q)
		return host.Response{}, nil
	})}
	th := domain.Thread{ID: "one", Target: policy.Target{Provider: "codex"}}
	err := c.repl(t.Context(), launch{selected: th, dir: testProject}, answers(t, "/busy queue", "ask", "/busy reject", "/resume bad", "/scratch", "/status", "/plan", "/exit"))
	if err != nil || log.String() != "hive: status�\nhive: list�\n" || !strings.Contains(out.String(), "Workspace  scratch (unassigned)\n") || !strings.Contains(out.String(), "Switched to plan mode. Use /permissions default to resume normal work.") {
		t.Fatal(err, out.String(), log.String())
	}
}

func TestRejectedSubmissionDoesNotChangeConversation(t *testing.T) {
	var out, log strings.Builder
	var current string
	calls := 0
	api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		calls++
		switch calls {
		case 1:
			if q.Op != host.Send || q.Submit.Text != "begin" {
				t.Fatal(q)
			}
			turn := displayedTurn()
			current = q.Submit.Key
			turn.At.Project = "/other"
			return answerFor(q, turn), nil
		case 2:
			if q.Op != host.Send || q.Submit.Thread != current || q.Submit.Provider != "pi" {
				t.Fatal(q)
			}
			return host.Response{Accepted: &domain.Effect{Thread: "uncommitted"}}, errors.New("refused\x1b")
		case 3:
			if q.Op != host.Status || q.Thread != current {
				t.Fatal(q)
			}
			return host.Response{Status: &usecase.ThreadStatus{Thread: domain.Thread{ID: q.Thread}}}, nil
		case 4:
			if q.Op != host.Usage || q.Thread != current {
				t.Fatal(q)
			}
			return host.Response{}, errors.New("no usage")
		default:
			t.Fatal("extra API call")
		}
		return host.Response{}, nil
	})
	c := Client{API: api, Out: &out, Err: &log}
	err := c.repl(t.Context(), launch{dir: testProject, prompt: "begin"}, answers(t, "next", "/status", "/exit"))
	if err != nil || calls != 4 {
		t.Fatal(calls, err)
	}
	includes(t, out.String(), "["+current+" pi] › ", "Next target  pi  Workspace  /other")
	includes(t, log.String(), "hive: refused�\n", "hive: no usage\n")
}

func TestLostConnectionKeepsStartedThread(t *testing.T) {
	var log strings.Builder
	var sent []usecase.Submit
	api := fakeAPI(func(_ context.Context, q host.Request, h host.Events) (host.Response, error) {
		switch q.Op {
		case host.Send:
			sent = append(sent, q.Submit)
			if len(sent) == 1 {
				h.Started("th-1", q.Submit.Key)
				return host.Response{}, errors.New("server connection lost")
			}
			return answerFor(q, displayedTurn()), nil
		case host.Status:
			return host.Response{Status: &usecase.ThreadStatus{Thread: domain.Thread{ID: q.Thread}}}, nil
		}
		return host.Response{}, nil
	})
	c := Client{API: api, Out: &strings.Builder{}, Err: &log}
	if err := c.repl(t.Context(), launch{dir: testProject, skip: true}, answers(t, "first", "second", "/exit")); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 2 || sent[0].Thread != "" || sent[1].Thread != "th-1" {
		t.Fatalf("second message left the started thread: %+v", sent)
	}
	includes(t, log.String(), "hive: server connection lost\n")
}

func TestMemorySelectionOnlyAffectsItsOwnScope(t *testing.T) {
	for _, tc := range []struct {
		first, second       string
		share, global, skip bool
	}{
		{"/memory off", "/global-memory on", false, true, true},
		{"/memory on", "/global-memory off", true, false, false},
		{"/global-memory on", "/memory on", true, true, false},
		{"/global-memory off", "/memory off", false, false, true},
	} {
		called := false
		api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
			s := q.Submit
			if called || q.Op != host.Send || s.IncludeMemory != tc.share || s.IncludeGlobal != tc.global || s.SkipMemory != tc.skip {
				t.Fatal(tc, q)
			}
			called = true
			return answerFor(q, displayedTurn()), nil
		})
		n, _, log := client(t, api, tc.first+"\n"+tc.second+"\nask\n/exit\n", true)
		if n != 0 || !called {
			t.Fatal(tc, log)
		}
	}
}

func TestInvalidPlanClearsOnlyOneOffBypass(t *testing.T) {
	for _, mode := range []policy.Permission{policy.Auto, policy.Bypass} {
		called := false
		api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
			want := policy.Auto
			if mode == policy.Bypass {
				want = policy.Default
			}
			if called || q.Op != host.Send || q.Submit.Text != "next" || q.Submit.Permission != want {
				t.Fatal(mode, q)
			}
			called = true
			return answerFor(q, displayedTurn()), nil
		})
		n, _, log := client(t, api, "/permissions "+mode.Name()+"\n/plan forbidden\nnext\n/exit\n", true)
		if n != 0 || !called || !strings.Contains(log, usecase.ErrPlanUnavailable.Error()) {
			t.Fatal(mode, log)
		}
	}
}

func TestRenderAcknowledgementsAndTypedResults(t *testing.T) {
	for _, tc := range []struct {
		op   host.Op
		r    host.Response
		want string
	}{
		{host.Inspect, host.Response{}, ""},
		{host.Inspect, host.Response{Output: "diff\x1b"}, "diff�\n"},
		{host.Enqueue, host.Response{Enqueued: &usecase.EnqueueResult{Thread: "th", Key: "id", Waiting: true}}, "[th] queued  request=id\n"},
		{host.Steer, host.Response{Steered: &host.SteerResult{Thread: "th", Run: "run", Key: "id", Delivery: agent.Accepted}}, "[th] request=run  steer=id  accepted\n"},
		{host.Clear, host.Response{}, "Next turn starts a fresh session (history preserved)\n"},
	} {
		var b strings.Builder
		(Client{Out: &b}).render(tc.op, tc.r, "")
		if b.String() != tc.want {
			t.Fatalf("%s got %q want %q", tc.op, b.String(), tc.want)
		}
	}
	result := host.Response{Outcome: &usecase.Outcome{}, Timeline: &usecase.Timeline{}}
	if payload(host.Send, result) != result.Outcome || payload(host.Context, result) != result.Timeline {
		t.Fatal("unexpected JSON envelope")
	}
}
