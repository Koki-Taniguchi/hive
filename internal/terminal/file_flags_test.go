package terminal

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/mention"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestFileFlagBoundsBeforeIO(t *testing.T) {
	var flags fileFlags
	for range 100 {
		if err := flags.add("x"); err != nil {
			t.Fatal(err)
		}
	}
	if err := flags.add("x"); err != mention.ErrLimit || len(flags) != 100 {
		t.Fatal(len(flags), err)
	}
	for _, args := range [][]string{
		{"-p", "--file"}, {"--file="}, {"--file", "../file", "-p", "ask"},
		{"-p", "--file=x", "--provider", "codex", "--provider", "pi", "ask"},
		{"thread", "send", "--file", "x", "--queue", "id", "ask"},
		{"queue", "add", "--file=x", "id", "ask"},
		{"thread", "start", "--scratch", "--file", "x", "ask"},
		{"thread", "start", "--worktree", "--file=x", "ask"},
		{"thread", "start", "--file=x", "--provider", "pi", "--provider", "codex", "ask"},
		{"thread", "start", "--file", "x#L0", "ask"},
	} {
		c := Client{Projects: fixtureProjects{}, Err: io.Discard, Out: io.Discard, Interactive: true, Connect: func(context.Context, bool) (host.Executor, error) {
			t.Fatal("unexpected connection", args)
			return nil, nil
		}}
		if got := c.Run(t.Context(), args); got != 1 {
			t.Fatal(got, args)
		}
	}
}

func TestFileReadFailuresSendNoSubset(t *testing.T) {
	ctx := t.Context()
	args := fileFlags{"ok", "missing"}
	c := Client{Projects: fixtureProjects{}, Files: localFiles(fixtureFile), Out: io.Discard, Err: io.Discard}
	if partial, err := args.read(ctx, c.Files, testProject); err == nil || !partial.Empty() {
		t.Fatal(partial, err)
	}
	if _, err := c.threadFiles(ctx, usecase.Submit{}, args); err != domain.ErrAttachmentWorkspace {
		t.Fatal(err)
	}
	failure := errors.New("cannot read status")
	c.API = fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		if q.Op != host.Status {
			t.Fatal(q)
		}
		return host.Response{}, failure
	})
	if _, e := c.threadFiles(ctx, usecase.Submit{Thread: "id"}, args); e != failure {
		t.Fatal(e)
	}
	for _, line := range []string{"-p --file ok --file missing ask", "thread start --file ok --file missing ask", "thread send --file ok id ask"} {
		if code := c.Run(ctx, strings.Fields(line)); code != 1 {
			t.Fatal(line, code)
		}
	}
}

func TestFileFlagsUseTheSelectedProjectOrThread(t *testing.T) {
	th := domain.Thread{Project: testProject, ID: "id", Workspace: domain.Workspace{Directory: "/worktree"}, Target: policy.Target{Provider: "pi"}}
	for _, tc := range []struct {
		args, dir, input string
		tty              bool
	}{
		{"-C /link -p --file a#L2 --file=dir ask", testProject, "", false},
		{"exec --file a#L2 --file dir -", testProject, "ask", false},
		{"--file a#L2 --file dir", testProject, "ask\n/exit\n", true},
		{"--file a#L2 --file dir ask", testProject, "/exit\n", true},
		{"-c --file a#L2 --file dir", "/worktree", "ask\n/exit\n", true},
		{"-p --resume=id --file a#L2 --file dir ask", "/worktree", "", false},
		{"thread start --file a#L2 --file dir /link ask", testProject, "", false},
		{"thread send --file a#L2 --file dir id ask", "/worktree", "", false},
		{"thread fork --file a#L2 --file dir id ask", "/worktree", "", false},
	} {
		t.Run(tc.args, func(t *testing.T) {
			var out, log bytes.Buffer
			count := 0
			c := Client{Projects: fixtureProjects{}, Interactive: tc.tty, Files: localFiles(fixtureFile), In: strings.NewReader(tc.input), Out: &out, Err: &log}
			c.API = fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
				switch q.Op {
				case host.List:
					return host.Response{Threads: []domain.Thread{th}}, nil
				case host.Status:
					if q.Thread != "id" {
						t.Fatal(q)
					}
					return host.Response{Status: &usecase.ThreadStatus{Thread: th}}, nil
				case host.Context:
					return host.Response{Timeline: &usecase.Timeline{Thread: th}}, nil
				case host.Send:
					count++
					s := q.Submit
					items := s.Files.Items()
					if !s.Files.Matches(tc.dir) || len(items) != 2 || items[0].String() != "a#L2" || !items[1].Folder || items[0].Text != "selected "+tc.dir+"/a#L2\x1b\u202e" || s.Text != "ask" {
						t.Fatal(s, items)
					}
					return answerFor(q, domain.Turn{Status: domain.Completed, Files: s.Files.References(), At: policy.Anchor{Project: testProject, Target: th.Target}}), nil
				default:
					t.Fatal(q)
					return host.Response{}, nil
				}
			})
			if code := c.Run(t.Context(), strings.Fields(tc.args)); code != 0 || count != 1 {
				t.Fatal(code, count, out.String(), log.String())
			}
			if strings.Contains(out.String(), "+files:2") != strings.HasPrefix(tc.input, "ask\n") {
				t.Fatal(out.String())
			}
		})
	}
}

func TestOneFileAtLaunch(t *testing.T) {
	var out bytes.Buffer
	c := Client{Projects: fixtureProjects{}, Out: &out, Err: io.Discard, Files: localFiles(fixtureFile)}
	q, machine, err := c.start(t.Context(), []string{"-p", "--file", "a#L2 -- check", "work"})
	if err != nil || machine || q.Op != host.Send || q.Submit.Files.Len() != 1 || q.Submit.Text != "work" {
		t.Fatal(q, err)
	}
	v, e := q.Submit.Files.At(1)
	if e != nil || v.Comment != "check" || v.String() != "a#L2" {
		t.Fatal(v, e)
	}
}

func TestFileSelectionAfterConnectionOnly(t *testing.T) {
	c := Client{Projects: fixtureProjects{}, Out: io.Discard, Err: io.Discard,
		Connect: func(context.Context, bool) (host.Executor, error) { return nil, errors.New("offline") },
		Files: localFiles(func(string, mention.Location) (string, bool, error) {
			t.Fatal("read on rejected request")
			return "", false, nil
		})}
	if c.Run(t.Context(), []string{"thread", "start", "--file", "a", "work"}) != 1 {
		t.Fatal("expected offline error")
	}
}

func TestResumeAnotherProjectBeforeSelectingMoreFiles(t *testing.T) {
	th := domain.Thread{ID: "old", Project: "/elsewhere", Target: policy.Target{Provider: "pi"}}
	var out, log bytes.Buffer
	c := Client{Projects: fixtureProjects{}, Out: &out, Err: &log, Interactive: true, In: strings.NewReader("/mention b\n/exit\n"), Files: localFiles(fixtureFile)}
	c.API = fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		switch q.Op {
		case host.List:
			return host.Response{Threads: []domain.Thread{th}}, nil
		case host.Context:
			return host.Response{Timeline: &usecase.Timeline{Thread: th}}, nil
		case host.Status:
			return host.Response{Status: &usecase.ThreadStatus{Thread: th}}, nil
		default:
			t.Fatal(q)
			return host.Response{}, nil
		}
	})
	if code := c.Run(t.Context(), []string{"--resume=old", "--all", "--file", "a"}); code != 0 || log.Len() != 0 || !strings.Contains(out.String(), "Attached #2  b") {
		t.Fatal(code, log.String(), out.String())
	}
}
