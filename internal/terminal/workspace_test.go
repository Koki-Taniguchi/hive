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

func TestWorkspaceRequests(t *testing.T) {
	for _, line := range []string{"git status", "git status a b", "git diff --source turn a", "git diff --source base a x", "git diff --revision rev a", "thread start --scratch . hello", "thread move id", "thread send --worktree id x", "thread send --memory --no-memory id x"} {
		if _, _, err := parse(nil, strings.Fields(line)); err == nil {
			t.Fatal(line)
		}
	}
	q, _, err := parse(nil, strings.Fields("thread start --worktree --branch work --base main --checkpoints msg"))
	if err != nil || !q.Submit.Worktree || q.Submit.Branch != "work" || q.Submit.Base != "main" || !q.Submit.Checkpoints {
		t.Fatal(q, err)
	}
	q, _, err = parse(nil, strings.Fields("thread start --scratch msg"))
	if err != nil || !q.Submit.Scratch || q.Submit.Project != "" {
		t.Fatal(q, err)
	}
	q, _, err = parse(nil, strings.Fields("thread move a ."))
	if err != nil || q.Op != host.Move || q.Project == "" {
		t.Fatal(q, err)
	}
	q, _, err = parse(nil, strings.Fields("git diff --search token --path x --ignore-space a k"))
	if err != nil || q.Thread != "a" || q.Key != "k" || q.Inspection != (domain.Inspection{Action: "diff", Source: "turn", Path: "x", Search: "token", IgnoreSpace: true}) {
		t.Fatal(q, err)
	}
	q, _, err = parse(nil, strings.Fields("git diff --source commit --revision ref a"))
	if err != nil || q.Inspection.Revision != "ref" || q.Inspection.Source != "commit" {
		t.Fatal(q, err)
	}
}
func TestWorkspaceREPL(t *testing.T) {
	var sends, reads int
	api := fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
		switch q.Op {
		case host.Send:
			sends++
			if (sends == 1) != q.Submit.Worktree || (sends == 2) != q.Submit.Scratch || sends == 1 && q.Submit.Base != "main" {
				t.Fatal(q)
			}
			return answerFor(q, domain.Turn{Status: domain.Completed, At: policy.Anchor{Project: "/project"}, CaptureError: "capture failed"}), nil
		case host.Inspect:
			reads++
			if reads == 1 && q.Inspection.Action != "status" || reads == 2 && q.Key != "key" {
				t.Fatal(q)
			}
			return host.Response{Output: "result\x1b"}, nil
		case host.Show:
			return host.Response{Timeline: &usecase.Timeline{Thread: domain.Thread{ID: q.Thread, Workspace: domain.Workspace{Branch: "branch-name"}}, Turns: []domain.Turn{{CaptureError: "failed"}}}}, nil
		case host.AutoMemory:
			return host.Response{}, nil
		default:
			t.Fatal(q)
		}
		return host.Response{}, nil
	})
	code, out, errs := client(t, api, "/memory auto on\n/worktree main\none\n/git\n/diff key\n/history\n/scratch\ntwo\n/quit\n", true)
	if code != 0 || sends != 2 || reads != 2 || !strings.Contains(out, "branch-name") || strings.Contains(out, "\x1b") || !strings.Contains(errs, "capture failed") {
		t.Fatal(out, errs)
	}
	code, out, _ = client(t, api, "", false, "git", "status", "--json", "id")
	if code != 0 || !strings.Contains(out, "output") {
		t.Fatal(code, out)
	}
}
