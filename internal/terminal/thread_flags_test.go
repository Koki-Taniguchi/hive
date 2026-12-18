package terminal

import (
	"context"
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/catalog"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestListSearchAndThreadStateChanges(t *testing.T) {
	assertRequest(t, "thread list --state running --project /link", host.Request{Op: host.List, Query: catalog.Query{State: "running", Project: testProject}})
	assertRequest(t, "thread search --exact --project /link find", host.Request{Op: host.List, Query: catalog.Query{Text: "find", Exact: true, Project: testProject}})
	assertRequest(t, "thread list", host.Request{Op: host.List})
	assertRequest(t, "thread search find", host.Request{Op: host.List, Query: catalog.Query{Text: "find"}})
	for action, value := range map[string]string{"rename": "new", "retitle": "", "pin": "", "unpin": "", "settle": "", "snooze": "reset", "archive": "", "restore": "", "undo-state": ""} {
		line := "thread " + action + " id " + value
		assertRequest(t, line, host.Request{Op: host.Organize, Thread: "id", Edit: usecase.ThreadChange{Action: action, Value: value}})
		rejectCommands(t, line+" extra")
	}
	rejectCommands(t, "thread list --project missing", "thread search --project missing text", "thread status --before id", "thread list --search word")
	for _, args := range [][]string{{"thread", "search", ""}, {"thread", "follow", "", "key"}, {"thread", "follow", "id", ""}, {"thread", "follow", "id", "key", "another"}} {
		if _, _, err := parse(nil, args); err == nil {
			t.Error(args)
		}
	}
}

func TestThreadRequestsKeepProviderAndSubmissionFieldsSeparate(t *testing.T) {
	for _, op := range []host.Op{host.Context, host.Show, host.Status, host.Compact, host.Clear} {
		assertRequest(t, "thread "+string(op)+" id", host.Request{Op: op, Thread: "id"})
	}
	assertRequest(t, "thread stop id key", host.Request{Op: host.Stop, Thread: "id", Key: "key"})
	assertRequest(t, "thread follow id key", host.Request{Op: host.Follow, Thread: "id", Key: "key"})
	assertRequest(t, "thread rewind id key", host.Request{Op: host.Rewind, Thread: "id", Key: "key"})
	assertRequest(t, "thread configure --provider pi --model fast id", host.Request{Op: host.Configure, Provider: "pi", Model: "fast", Thread: "id"})
	assertRequest(t, "thread send --request-id key --provider pi/fast id ask", host.Request{Op: host.Send, Submit: usecase.Submit{Key: "key", Thread: "id", Provider: "pi", Model: "fast", Text: "ask"}})
	assertRequest(t, "thread start --request-id key --worktree /link ask", host.Request{Op: host.Send, Submit: usecase.Submit{Key: "key", Project: testProject, Worktree: true, Text: "ask"}})
	assertRequest(t, "thread fork --request-id key id ask", host.Request{Op: host.Send, Submit: usecase.Submit{Key: "key", Parent: "id", Text: "ask"}})
	assertRequest(t, "thread steer --steer-id note id run more", host.Request{Op: host.Steer, Key: "run", Submit: usecase.Submit{Thread: "id", Key: "note", Text: "more"}})
	assertRequest(t, "queue add --request-id key id work", host.Request{Op: host.Enqueue, Submit: usecase.Submit{Key: "key", Thread: "id", Text: "work"}})
	rejectCommands(t, "thread start x y z", "thread start --provider= ask", "thread send --no-memory --global-memory id hi", "queue fork id hi", "memory fork id hi", "thread add id hi", "bogus start work")
	for _, args := range [][]string{nil, {"thread", "fork", "", "body"}, {"thread", "configure", "--provider", "", "id"}} {
		if _, json, err := parse(nil, args); err == nil || json {
			t.Error(args)
		}
	}
}

func TestVerboseIsOptInForEachConversationRead(t *testing.T) {
	for _, args := range []string{"start|hi", "send|id hi", "follow|id key", "context|id", "show|id"} {
		action, values, _ := strings.Cut(args, "|")
		for _, flag := range []string{"", " --verbose"} {
			var opts clientOptions
			_, _, err := parseCommand(fixtureProjects{}, nil, strings.Fields("thread "+action+flag+" "+values), &opts)
			if err != nil || opts.verbose != (flag != "") {
				t.Fatal(args, flag, err)
			}
		}
	}
}

func TestGeneratedRequestIDsDoNotReplayIndependentTurns(t *testing.T) {
	seen := make(map[string]bool)
	for range 5 {
		for _, cmd := range []string{"thread start work", "thread send id work", "thread steer id run next", "queue add id work"} {
			q, _, err := parse(nil, strings.Fields(cmd))
			id := q.Submit.Key
			b, decode := hex.DecodeString(id)
			if err != nil || decode != nil || len(b) != 16 || seen[id] || strings.Trim(id, "0") == "" {
				t.Fatal(cmd, id, err, decode)
			}
			seen[id] = true
		}
	}
}

type boundExecutor struct{ host.Executor }

func TestConnectorInstallsOnlyASuccessfulEndpoint(t *testing.T) {
	old, next := new(boundExecutor), new(boundExecutor)
	c := Client{API: old, Connect: func(_ context.Context, persistent bool) (host.Executor, error) {
		if persistent {
			return next, io.ErrClosedPipe
		}
		return next, nil
	}}
	if err := c.bind(t.Context(), true); !errors.Is(err, io.ErrClosedPipe) || c.API != old {
		t.Fatal(c.API, err)
	}
	if err := c.bind(t.Context(), false); err != nil || c.API != next {
		t.Fatal(c.API, err)
	}
	if _, _, err := parse(nil, []string{"thread"}); err == nil {
		t.Fatal("missing action")
	}
}

func TestByteLimitAcceptsExactly120000FourByteRunes(t *testing.T) {
	body := strings.Repeat("🌙", 120000)
	if got, err := content(strings.NewReader(body), "-"); got != body || err != nil {
		t.Fatal(len(got), err)
	}
	if got, err := content(strings.NewReader(body+"a"), "-"); got != "" || err == nil {
		t.Fatal(len(got), err)
	}
}

func TestErrorOutputDistinguishesTextAndJSON(t *testing.T) {
	api := fakeAPI(func(context.Context, host.Request, host.Events) (host.Response, error) {
		return host.Response{Outcome: &usecase.Outcome{Turn: domain.Turn{Status: domain.Interrupted}}}, errors.New("unavailable")
	})
	for flag, want := range map[string]string{"": "hive: unavailable\n", "--json": "{\"error\":\"unavailable\"}\n"} {
		n, out, log := client(t, api, "", false, strings.Fields("thread list "+flag)...)
		if n != 1 || out != "" || log != want {
			t.Fatal(n, out, log)
		}
	}
}

func TestMoveDoesNotUseTheWorkingDirectoryAsAFallback(t *testing.T) {
	assertRequest(t, "thread move conversation /link", host.Request{Op: host.Move, Thread: "conversation", Project: testProject})
	for _, args := range [][]string{
		{"conversation"}, {"conversation", ""}, {"", "/link"}, {"conversation", "/link", "extra"}, {"conversation", "/missing"},
	} {
		if _, _, err := parse(nil, append([]string{"thread", "move"}, args...)); err == nil {
			t.Fatal(args)
		}
	}
}

func TestEmptyProviderNeverStartsAComparison(t *testing.T) {
	for _, args := range [][]string{
		{"--provider=", "--provider", "pi", "ask"},
		{"--provider", "pi", "--provider", "", "ask"},
	} {
		if _, _, err := parse(nil, append([]string{"thread", "start"}, args...)); err == nil {
			t.Fatal(args)
		}
	}
}
