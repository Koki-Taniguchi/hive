package terminal

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestDefaultAutoPermissionStaysStickyAcrossProviderSwitches(t *testing.T) {
	var seen []string
	api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		if q.Op == host.Send {
			seen = append(seen, q.Submit.Provider+":"+q.Submit.Permission.Name())
			return answerFor(q, domain.Turn{
				Status: domain.Completed,
				At:     policy.Anchor{Thread: q.Submit.ThreadID(), Target: policy.Target{Provider: q.Submit.Provider, Model: q.Submit.Model}},
			}), nil
		}
		return host.Response{}, nil
	})
	var out, errBuf bytes.Buffer
	c := Client{
		API:                   api,
		Out:                   &out,
		Err:                   &errBuf,
		DefaultAutoPermission: true,
	}
	in := answers(t,
		"first on codex",
		"/model claude/opus",
		"second on claude",
		"/model agy/gemini-4-neon-high",
		"third on agy",
		"/auto off",
		"fourth default",
		"/quit",
	)
	if err := c.repl(context.Background(), launch{dir: testProject, provider: "codex"}, in); err != nil {
		t.Fatalf("repl failed: %v", err)
	}
	want := []string{"codex:auto", "claude:auto", "agy:auto", "agy:default"}
	if strings.Join(seen, ",") != strings.Join(want, ",") {
		t.Fatalf("permissions = %v, want %v", seen, want)
	}
}

func TestSessionAlwaysAllowSkipsSubsequentPrompts(t *testing.T) {
	var prompts int
	var decisions []bool
	api := fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
		if q.Op == host.Send {
			for range 2 {
				dec := h.Confirm(ctx, agent.Approval{Run: q.Submit.Key, Action: "claude WebSearch", Details: `{"query":"go"}`})
				decisions = append(decisions, dec.Allow)
			}
			return answerFor(q, domain.Turn{Status: domain.Completed}), nil
		}
		return host.Response{}, nil
	})
	var out, errBuf bytes.Buffer
	// 1st approval answers "always" (cooked mode); 2nd approval must auto-allow without reading another line.
	in := answers(t, "search something", "always", "/quit")
	c := Client{API: api, Out: &out, Err: &errBuf, ANSI: true}
	if err := c.repl(context.Background(), launch{dir: testProject, provider: "claude"}, in); err != nil {
		t.Fatalf("repl failed: %v", err)
	}
	_ = prompts
	if len(decisions) != 2 || !decisions[0] || !decisions[1] {
		t.Fatalf("expected both actions allowed via session rule, got %v", decisions)
	}
	if !strings.Contains(errBuf.String(), "Auto-allowed claude WebSearch (session)") {
		t.Fatalf("expected auto-allowed notice, got %q", errBuf.String())
	}

	// Overlay hotkey 'a' also sets always=true.
	errBuf.Reset()
	c.Raw = func() (func(), error) { return func() {}, nil }
	lr := lineinput.New(strings.NewReader("a"), &errBuf)
	dec, always, handled := c.reviewOverlay(context.Background(), lr, agent.Approval{Run: "r1", Action: "codex command"})
	if !handled || !dec.Allow || !always {
		t.Fatalf("overlay 'a' returned dec=%+v always=%v handled=%v", dec, always, handled)
	}
}

func TestFailedToolCallDisplaysErrorSummary(t *testing.T) {
	exit1 := 1
	api := fakeAPI(func(_ context.Context, q host.Request, h host.Events) (host.Response, error) {
		if q.Op == host.Send && h.Activity != nil {
			h.Activity(activity.Event{Item: activity.Item{Number: 1, Kind: activity.Command, State: activity.Running}, Tool: "Bash", Input: "printf x > Formula/a.rb"})
			h.Activity(activity.Event{Item: activity.Item{Number: 1, Kind: activity.Command, State: activity.Running}, Delta: true, Output: "zsh: read-only file system: Formula/a.rb\n"})
			h.Activity(activity.Event{Item: activity.Item{Number: 1, Kind: activity.Command, State: activity.Failed, ExitCode: &exit1}, Tool: "Bash"})
		}
		return host.Response{Outcome: &usecase.Outcome{Turn: domain.Turn{
			Key: q.Submit.Key, Status: domain.Completed,
			At: policy.Anchor{Thread: q.Submit.ThreadID(), Target: policy.Target{Provider: "codex"}},
		}}}, nil
	})
	var out, errBuf bytes.Buffer
	c := Client{API: api, Out: &out, Err: &errBuf, ANSI: true, Interactive: true}
	_, err := c.call(context.Background(), host.Request{Op: host.Send, Submit: usecase.Submit{Key: "k1", Provider: "codex", Text: "run"}}, false, nil)
	if err != nil {
		t.Fatalf("call failed: %v", err)
	}
	if !strings.Contains(errBuf.String(), "exit 1") || !strings.Contains(errBuf.String(), "read-only file system") {
		t.Fatalf("expected error summary beside exit 1, got:\n%s", errBuf.String())
	}
	if extractErrorSummary("\n\n  ") != "" || extractErrorSummary("plain stdout line") != "" {
		t.Fatal("expected empty summary for non-diagnostic output")
	}
}
