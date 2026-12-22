package terminal

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestSlashAndMentionCompletion(t *testing.T) {
	c := Client{Capabilities: func(p string) agent.Capabilities { return agent.Capabilities{Plan: p == "claude"} }}
	d := dialogue{provider: "claude"}

	if got := c.complete(d, ""); len(got.Candidates) != 0 {
		t.Fatal(got)
	}
	// Unique command appends trailing space.
	got := c.complete(d, "/comp")
	if got.Start != 0 || !slices.Equal(got.Candidates, []string{"/compact "}) {
		t.Fatalf("got %+v", got)
	}
	// /plan offered for claude, omitted for pi.
	got = c.complete(d, "/pl")
	if !slices.Equal(got.Candidates, []string{"/plan "}) {
		t.Fatalf("got %+v", got)
	}
	got = c.complete(dialogue{provider: "pi"}, "/pl")
	if len(got.Candidates) != 0 {
		t.Fatalf("pi must not complete /plan: %+v", got)
	}
	// Dynamic /permissions completion based on current provider.
	got = c.complete(dialogue{provider: "codex"}, "/permissions w")
	if got.Start != len("/permissions ") || !slices.Equal(got.Candidates, []string{"workspace-write"}) {
		t.Fatalf("got %+v", got)
	}
	// Static subcommand completion.
	got = c.complete(d, "/queue p")
	if !slices.Equal(got.Candidates, []string{"pause"}) {
		t.Fatalf("got %+v", got)
	}
	// Multi-argument option completion via Tab.
	got = c.complete(d, "/team set c")
	if !slices.Equal(got.Candidates, []string{"coding", "compactor"}) {
		t.Fatalf("/team set c = %+v", got)
	}
	got = c.complete(d, "/team set p")
	if !slices.Equal(got.Candidates, []string{"planner"}) {
		t.Fatalf("/team set p = %+v", got)
	}
	got = c.complete(d, "/team use p")
	if !slices.Equal(got.Candidates, []string{"planner"}) {
		t.Fatalf("/team use p = %+v", got)
	}
	got = c.complete(d, "/diff --source w")
	if !slices.Equal(got.Candidates, []string{"working"}) {
		t.Fatalf("/diff --source w = %+v", got)
	}
	got = c.complete(d, "/compact auto o")
	if !slices.Equal(got.Candidates, []string{"off", "on"}) {
		t.Fatalf("/compact auto o = %+v", got)
	}
	// @delegation mention completion with multibyte prefix.
	got = c.complete(d, "テストを @cl")
	if got.Start != len([]rune("テストを ")) || !slices.Equal(got.Candidates, []string{"@claude "}) {
		t.Fatalf("got %+v", got)
	}
	// Normal word returns empty completion.
	if got := c.complete(d, "hello world"); len(got.Candidates) != 0 {
		t.Fatalf("got %+v", got)
	}
}

func TestREPLUsesRawEditorWithHistoryAndCompletion(t *testing.T) {
	var out, errOut bytes.Buffer
	var sent []string
	api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		if q.Op == host.Send {
			sent = append(sent, q.Submit.Text)
			return host.Response{Outcome: &usecase.Outcome{
				Turn: domain.Turn{
					Key:    q.Submit.Key,
					Status: domain.Completed,
					Route:  policy.Fresh,
					At:     policy.Anchor{Thread: "t1", Target: policy.Target{Provider: "codex"}},
					Reply:  agent.Result{Text: "ok"},
				},
			}}, nil
		}
		return host.Response{}, nil
	})
	// 1) Type "first", Enter; 2) Press Up to recall "first", append "!", Enter; 3) Tab-complete "/ex" + Enter.
	input := "first\r" + "\x1b[A!\r" + "/ex\t\r"
	rawCalls := 0
	c := Client{
		Projects:    fixtureProjects{},
		API:         api,
		ANSI:        true,
		Interactive: true,
		In:          strings.NewReader(input),
		Out:         &out,
		Err:         &errOut,
		Raw: func() (func(), error) {
			rawCalls++
			return func() {}, nil
		},
		Width: func() int { return 80 },
	}
	in := lineinput.New(c.In, c.Err)
	if err := c.repl(context.Background(), launch{dir: "/repo", provider: "codex"}, in); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(sent, []string{"first", "first!"}) {
		t.Fatalf("sent = %v", sent)
	}
	if rawCalls != 3 {
		t.Fatalf("expected 3 raw editor calls, got %d", rawCalls)
	}
}
