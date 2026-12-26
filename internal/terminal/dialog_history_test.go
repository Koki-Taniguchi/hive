package terminal

import (
	"bytes"
	"context"
	"io"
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

func TestResumeRestoresWhatTheFollowedRunWasTold(t *testing.T) {
	thread, done := selectedRun()
	done.Prompt = "go on"
	turn := done
	turn.Status = domain.Running
	done.Steers = []domain.Steer{{Key: "s", Text: "read-only from now on", Delivery: agent.Accepted}}
	api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		switch q.Op {
		case host.Context:
			return host.Response{Timeline: &usecase.Timeline{Thread: thread}, Pending: &turn}, nil
		case host.Follow:
			return host.Response{Outcome: &usecase.Outcome{Turn: done}}, nil
		}
		return host.Response{}, nil
	})
	_, prompts, err := Client{API: api, Out: io.Discard, Err: io.Discard}.openSelectedWithPrompts(t.Context(), thread)
	if want := []string{"go on", "read-only from now on"}; err != nil || !slices.Equal(prompts, want) {
		t.Fatalf("restored %q (%v), want %q", prompts, err, want)
	}
}

func TestResumeSanitizesRestoredHistoryPrompts(t *testing.T) {
	rawPrompt := "hello \x1b[2Jworld\x07\x00\n\tsecond\u009bline\u202e!"
	api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		if q.Op == host.Context {
			return host.Response{Timeline: &usecase.Timeline{
				Thread: domain.Thread{ID: "t1", Project: "/repo", Target: policy.Target{Provider: "codex"}},
				Turns: []domain.Turn{
					{Key: "r1", Prompt: rawPrompt, Status: domain.Completed},
					{Key: "r2", Prompt: "\x1b[2J!rm -rf /", Status: domain.Completed},
					{Key: "r3", Prompt: "\x1b[2J", Status: domain.Completed},
				},
			}}, nil
		}
		return host.Response{}, nil
	})
	var out, errOut bytes.Buffer
	c := Client{API: api, Out: &out, Err: &errOut}
	_, prompts, err := c.openSelectedWithPrompts(t.Context(), domain.Thread{ID: "t1", Project: "/repo", Target: policy.Target{Provider: "codex"}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"hello world\n\tsecondline!"}
	if !slices.Equal(prompts, want) {
		t.Fatalf("restored prompts = %q, want %q", prompts, want)
	}

	// Up arrow and Ctrl+R must not emit raw ESC, C0, C1, or bidi controls to the terminal.
	for name, seq := range map[string]string{
		"up arrow": "\x1b[A\r",
		"ctrl+r":   "\x12hello\r\r",
	} {
		t.Run(name, func(t *testing.T) {
			var edOut bytes.Buffer
			ed := &lineinput.Editor{
				Reader: lineinput.New(strings.NewReader(seq), &edOut),
				Out:    &edOut,
				Raw:    func() (func(), error) { return func() {}, nil },
				Width:  func() int { return 80 },
				ANSI:   true,
			}
			for _, p := range prompts {
				ed.AddHistory(p)
			}
			got, err := ed.Edit(t.Context(), "> ")
			if err != nil || got != want[0] {
				t.Fatalf("got (%q, %v), want %q", got, err, want[0])
			}
			for _, bad := range []string{"\x1b[2J", "\x07", "\x00", "\u009b", "\u202e"} {
				if strings.Contains(edOut.String(), bad) {
					t.Fatalf("terminal output leaked %q: %q", bad, edOut.String())
				}
			}
		})
	}
}
