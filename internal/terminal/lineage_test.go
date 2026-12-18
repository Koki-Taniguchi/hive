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

func TestLineageCommands(t *testing.T) {
	for _, s := range []string{"thread fork", "thread fork x", "thread start --at a x", "thread fork --scratch a b", "thread rewind x", "thread context id x"} {
		if _, _, err := parse(nil, strings.Fields(s)); err == nil {
			t.Fatal(s)
		}
	}
	q, _, err := parse(nil, strings.Fields("thread fork --worktree --at b --provider pi a ask"))
	if err != nil || q.Submit.Parent != "a" || q.Submit.AtTurn != "b" || q.Submit.Text != "ask" || !q.Submit.Worktree || q.Submit.Provider != "pi" || q.Submit.Project != "" {
		t.Fatal(q, err)
	}
	q, _, err = parse(nil, strings.Fields("thread rewind --before --files a b"))
	if err != nil || q.Thread != "a" || q.Key != "b" || !q.Rewind.Before || !q.Rewind.Files {
		t.Fatal(q, err)
	}
	var child string
	var rewound bool
	selected := domain.Thread{ID: "a", Parent: "prev", Prefix: "at"}
	selected.Project = testProject
	api := fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
		switch q.Op {
		case host.List:
			return host.Response{Threads: []domain.Thread{selected}}, nil
		case host.Context:
			return host.Response{Timeline: &usecase.Timeline{Thread: selected, Turns: []domain.Turn{{At: policy.Anchor{Thread: "prev", Epoch: 1}, Prompt: "starter"}}}}, nil
		case host.Send:
			if q.Submit.Parent != "a" || q.Submit.Text != "next" {
				t.Fatal(q)
			}
			child = q.Submit.Key
			return answerFor(q, domain.Turn{Status: domain.Completed}), nil
		case host.Rewind:
			if q.Thread != child || q.Key != "turn" {
				t.Fatal(q)
			}
			rewound = true
		default:
			t.Fatal(q)
		}
		return host.Response{}, nil
	})
	code, out, log := client(t, api, "/context\n/resume a\n/context\n/fork next\n/rewind turn\n/quit\n", true)
	if code != 0 || child == "" || !rewound || !strings.Contains(out, "parent=prev") || !strings.Contains(out, "Rewound") || !strings.Contains(log, "/resume first") {
		t.Fatal(out, log)
	}
}
