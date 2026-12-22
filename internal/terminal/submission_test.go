package terminal

import (
	"context"
	"errors"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestRouteMessageSelectsExactlyOneWorkspace(t *testing.T) {
	for _, tc := range []struct {
		name   string
		state  dialogue
		detach bool
		want   usecase.Submit
	}{
		{"project", dialogue{dir: "/cwd"}, false, usecase.Submit{Project: "/cwd"}},
		{"worktree", dialogue{dir: "/cwd", worktree: true, base: "main"}, true, usecase.Submit{Project: "/cwd", Worktree: true, Base: "main"}},
		{"scratch", dialogue{dir: "/cwd", scratch: true}, false, usecase.Submit{Scratch: true}},
		{"fork", dialogue{id: "root", fork: true, busy: "queue"}, false, usecase.Submit{Parent: "root"}},
		{"clear", dialogue{reuse: "root", dir: "/cwd"}, false, usecase.Submit{Parent: "root", WorkspaceOnly: true}},
		{"detach", dialogue{id: "t", busy: "steer"}, true, usecase.Submit{Thread: "t"}},
		{"current", dialogue{id: "t", busy: "reject"}, false, usecase.Submit{Thread: "t"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// These paths must not need a status probe.
			q, err := (Client{}).routeMessage(t.Context(), tc.state, "text", tc.detach)
			tc.want.Text = "text"
			if err != nil || q.Op != host.Send || q.Submit != tc.want || q.Detach != tc.detach {
				t.Fatal(q, err)
			}
		})
	}
}

func TestRouteMessageRequiresMatchingStatus(t *testing.T) {
	active := domain.Thread{ID: "t", Active: "run"}
	offline := errors.New("offline")
	for _, tc := range []struct {
		name, busy string
		status     *usecase.ThreadStatus
		fail       error
		want       host.Op
		key        string
	}{
		{"no status", "queue", nil, nil, "", ""},
		{"wrong thread", "queue", &usecase.ThreadStatus{Thread: domain.Thread{ID: "other", Active: "run"}}, nil, "", ""},
		{"read failed", "steer", &usecase.ThreadStatus{Thread: active, CanSteer: true}, offline, "", ""},
		{"idle", "steer", &usecase.ThreadStatus{Thread: domain.Thread{ID: "t"}}, nil, host.Send, ""},
		{"unsupported", "steer", &usecase.ThreadStatus{Thread: active}, nil, "", ""},
		{"queued", "queue", &usecase.ThreadStatus{Thread: active, CanSteer: true}, nil, host.Enqueue, ""},
		{"steer", "steer", &usecase.ThreadStatus{Thread: active, CanSteer: true}, nil, host.Steer, "run"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			c := Client{API: fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
				calls++
				if q.Op != host.Status || q.Thread != "t" {
					t.Fatal(q)
				}
				return host.Response{Status: tc.status}, tc.fail
			})}
			q, err := c.routeMessage(t.Context(), dialogue{id: "t", busy: tc.busy}, "ask", false)
			if calls != 1 || q.Op != tc.want || q.Key != tc.key || (err != nil) != (tc.want == "") || tc.fail != nil && !errors.Is(err, tc.fail) {
				t.Fatal(calls, q, err)
			}
			if err == nil && q.Submit != (usecase.Submit{Thread: "t", Text: "ask"}) {
				t.Fatal(q)
			}
		})
	}
}

func TestSteerNeverCarriesNextTurnContext(t *testing.T) {
	opts := submissionOptions{key: "new", configured: true, budget: 2048, mcp: true}
	for _, op := range []host.Op{host.Steer, host.Enqueue} {
		for _, next := range []policy.Permission{"", policy.Auto, policy.Bypass} {
			d := dialogue{id: "t", provider: "claude", model: "m", access: permissionChoice{saved: policy.AcceptEdits, next: next}, share: true, global: true}
			q := host.Request{Op: op, Submit: usecase.Submit{Thread: "t", Text: "ask"}}
			if op == host.Steer {
				q.Key = "run"
				q.Submit.WriteMemory = true
				q.Submit.Permission = policy.Auto
			}
			err := d.prepareSubmission(&q, opts)
			if next == policy.Bypass {
				if err == nil || d.access.next != policy.Default || q.Submit.Key != "" {
					t.Fatal(op, next, d, q, err)
				}
				continue
			}
			want := usecase.Submit{Thread: "t", Key: "new", Text: "ask"}
			if op == host.Enqueue {
				want.Provider, want.Model, want.Permission = "claude", "m", next
				want.HistoryBudget, want.MCP, want.IncludeMemory, want.IncludeGlobal = 2048, true, true, true
				if d.access.next != "" {
					t.Fatal("queue did not consume override")
				}
			} else if d.access.next != next || q.Key != "run" {
				t.Fatal("steer changed pending choice or execution", d, q)
			}
			if err != nil || q.Submit != want || d.access.saved != policy.AcceptEdits {
				t.Fatal(q, err, d)
			}
		}
	}
}

func TestSubmissionGuardRequiresProjectOrExistingThread(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		initial                usecase.Submit
		configured, directFork bool
		want, guard            policy.Permission
	}{
		{"no settings", usecase.Submit{Project: "/p"}, false, false, policy.Auto, ""},
		{"settings", usecase.Submit{Project: "/p"}, true, false, policy.Auto, policy.WorkspaceWrite},
		{"thread", usecase.Submit{Thread: "t"}, false, false, policy.Auto, policy.WorkspaceWrite},
		{"scratch", usecase.Submit{Scratch: true}, true, false, policy.Auto, ""},
		{"fork text", usecase.Submit{Parent: "t"}, true, true, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := dialogue{access: permissionChoice{saved: policy.WorkspaceWrite, next: policy.Auto}, skip: true}
			q := host.Request{Op: host.Send, Submit: tc.initial}
			err := d.prepareSubmission(&q, submissionOptions{key: "send", configured: tc.configured, directFork: tc.directFork})
			if err != nil || q.Submit.Key != "send" || q.Submit.Permission != tc.want || q.Submit.ExpectedPermission != tc.guard || !q.Submit.SkipMemory {
				t.Fatal(q, err)
			}
		})
	}
}

func TestSessionDangerousAllowsSteerAndDefaultEnqueue(t *testing.T) {
	opts := submissionOptions{key: "new", configured: true, budget: 2048, mcp: true}
	d := dialogue{
		id: "t", provider: "codex", model: "m",
		access: permissionChoice{saved: policy.Default, dangerous: true, next: policy.Bypass},
		share:  true,
	}

	// Steer succeeds without carrying privileges and keeps dangerous on.
	steerQ := host.Request{Op: host.Steer, Key: "run", Submit: usecase.Submit{Thread: "t", Text: "nudge", Permission: policy.Auto}}
	if err := d.prepareSubmission(&steerQ, opts); err != nil {
		t.Fatalf("steer failed under dangerous: %v", err)
	}
	if steerQ.Submit != (usecase.Submit{Key: "new", Thread: "t", Text: "nudge"}) || !d.access.dangerous {
		t.Fatalf("steer = %+v access = %+v", steerQ.Submit, d.access)
	}

	// Enqueue succeeds with an empty Permission (unattended queue items never receive bypass) and keeps dangerous on.
	enqQ := host.Request{Op: host.Enqueue, Submit: usecase.Submit{Thread: "t", Text: "later"}}
	if err := d.prepareSubmission(&enqQ, opts); err != nil {
		t.Fatalf("enqueue failed under dangerous: %v", err)
	}
	if enqQ.Submit.Permission != "" || !d.access.dangerous {
		t.Fatalf("enqueue = %+v access = %+v", enqQ.Submit, d.access)
	}

	// Subsequent normal send still sends Bypass.
	sendQ := host.Request{Op: host.Send, Submit: usecase.Submit{Thread: "t", Text: "now"}}
	if err := d.prepareSubmission(&sendQ, opts); err != nil {
		t.Fatalf("send failed under dangerous: %v", err)
	}
	if sendQ.Submit.Permission != policy.Bypass || !d.access.dangerous {
		t.Fatalf("send = %+v access = %+v", sendQ.Submit, d.access)
	}

	// Direct fork sends Bypass for supported providers, empty for unsupported providers.
	forkQ := host.Request{Op: host.Send, Submit: usecase.Submit{Parent: "t", Text: "branch"}}
	if err := d.prepareSubmission(&forkQ, submissionOptions{key: "f1", directFork: true}); err != nil || forkQ.Submit.Permission != policy.Bypass {
		t.Fatalf("directFork = %+v err = %v", forkQ.Submit, err)
	}
	dACP := dialogue{id: "t", provider: "custom-acp", access: permissionChoice{dangerous: true, next: policy.Bypass}}
	forkACP := host.Request{Op: host.Send, Submit: usecase.Submit{Parent: "t", Text: "branch"}}
	if err := dACP.prepareSubmission(&forkACP, submissionOptions{key: "f2", directFork: true}); err != nil || forkACP.Submit.Permission != "" {
		t.Fatalf("directFork ACP = %+v err = %v", forkACP.Submit, err)
	}
}
