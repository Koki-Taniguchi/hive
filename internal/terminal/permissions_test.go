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

func TestNativePermissionsAtLaunchAndInThread(t *testing.T) {
	dir := testProject
	existing := domain.Thread{Project: dir, ID: "root", Target: policy.Target{Provider: "claude"}, Permission: policy.AcceptEdits}
	var requests []usecase.Submit
	api := fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
		switch q.Op {
		case host.List:
			return host.Response{Threads: []domain.Thread{existing}}, nil
		case host.Context:
			return host.Response{Timeline: &usecase.Timeline{Thread: existing}}, nil
		case host.Send:
			s := q.Submit
			requests = append(requests, s)
			mode := s.Permission
			if mode == policy.Default {
				mode = ""
			}
			return answerFor(q, domain.Turn{At: policy.Anchor{Permission: mode, Target: policy.Target{Provider: s.Provider}}, Status: domain.Completed}), nil
		case host.Enqueue:
			requests = append(requests, q.Submit)
			return queuedFor(q), nil
		}
		t.Fatal(q)
		return host.Response{}, nil
	})
	for _, args := range []string{
		"-p --permission-mode=acceptEdits hi", "-p --permission-mode no hi", "--permission-mode auto --permission-mode default -p hello",
		"thread start --permission-mode= q", "thread send --permission-mode auto --permission-mode auto root hi",
	} {
		if n, _, _ := client(t, api, "", false, strings.Fields(args)...); n == 0 {
			t.Fatal(args)
		}
	}
	if len(requests) != 0 {
		t.Fatal(requests)
	}
	for args, want := range map[string]policy.Permission{
		"thread start --permission-mode workspace-write hi":     policy.WorkspaceWrite,
		"queue add --permission-mode auto root hi":              policy.Auto,
		"-p --provider claude --permission-mode acceptEdits hi": policy.AcceptEdits,
		"-p -c --permission-mode default hi":                    policy.Default,
		"-p --permission-mode auto hi":                          policy.Auto,
	} {
		if n, _, log := client(t, api, "", false, strings.Fields(args)...); n != 0 || requests[len(requests)-1].Permission != want {
			t.Fatal(args, n, log, requests)
		}
	}
	requests = nil
	commands := []string{
		"/permissions", "/permissions workspace-write", "/permissions bypassPermissions", "q1", "q2",
		"/permissions auto", "/model codex", "q3", "/permissions workspace-write", "q4",
		"/permissions bypassPermissions", "/permissions bad", "q5", "/permissions bypassPermissions", "/queue add blocked",
		"/permissions auto", "/queue add safe", "/clear", "/permissions auto", "q6", "/exit", "",
	}
	code, out, logs := client(t, api, strings.Join(commands, "\n"), true, "-c")
	if code != 0 || !strings.Contains(out, "claude acceptEdits") || !strings.Contains(out, "bypassPermissions (once)") || !strings.Contains(logs, "skip command/edit prompts") || !strings.Contains(logs, "cannot apply") || !strings.Contains(logs, "not supported") {
		t.Fatal(code, out, logs)
	}
	want := []policy.Permission{policy.Bypass, "", policy.Default, policy.WorkspaceWrite, policy.Default, policy.Auto, policy.Auto}
	if len(requests) != len(want) || requests[0].ExpectedPermission != policy.AcceptEdits || !requests[len(want)-1].WorkspaceOnly {
		t.Fatal(requests)
	}
	for i, s := range requests {
		if s.Permission != want[i] {
			t.Errorf("request %d: %v", i, s)
		}
	}
	p := permissionChoice{saved: policy.Bypass}
	if p.current() != policy.Default || p.display() != "" {
		t.Fatal("offered a saved bypass")
	}
}
