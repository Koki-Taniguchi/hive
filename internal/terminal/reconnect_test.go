package terminal

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestReconnectNoticeAndUnfinishedLine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var in, out, logs lockedBuffer
		c := Client{Out: &out, Err: &logs, ANSI: true, Interactive: true, Width: func() int { return 60 },
			HasInput: func() bool { return in.String() != "" },
			Raw:      func() (func(), error) { return func() {}, nil }}
		frame := func() string {
			out.Reset()
			logs.Reset()
			time.Sleep(busyPollInterval * 3)
			synctest.Wait()
			return withoutSGR(logs.String() + out.String())
		}
		c.API = fakeAPI(func(_ context.Context, q host.Request, h host.Events) (host.Response, error) {
			if q.Op != host.Send {
				return host.Response{}, nil
			}
			h.Started(q.Submit.ThreadID(), q.Submit.Key)
			h.Text("first line\nan unfinished")
			if got := frame(); !strings.Contains(got, "first line\n") || !strings.Contains(got, "an unfinished\r\n") {
				t.Errorf("missing unfinished line %q", got)
			}
			h.Text(" " + strings.Repeat("長", 40) + "end")
			if got := frame(); !strings.Contains(got, "…長") || !strings.Contains(got, "長end\r") {
				t.Errorf("missing end of a long line %q", got)
			}
			h.Text("\n\n")
			if got := frame(); strings.Contains(got, "…長") || !strings.Contains(got, "an unfinished 長") {
				t.Errorf("finished line stayed in the panel %q", got)
			}
			h.Activity(activity.Reconnecting("Connection lost. Retry 1 in 2s"))
			if got := frame(); !strings.Contains(got, "↻ Connection lost. Retry 1 in 2s") || !strings.Contains(got, "Reconnecting…") {
				t.Errorf("missing notice %q", got)
			}
			h.Activity(activity.Reconnecting(""))
			if got := frame(); strings.Contains(got, "↻") || !strings.Contains(got, "Thinking…") {
				t.Errorf("notice after the retry started %q", got)
			}
			child := activity.Reconnecting("Connection lost. Retry 2 in 4s")
			child.Parent, child.Agent = 10001, "claude/m"
			h.Activity(activity.Event{Item: activity.Item{Number: 10001, Kind: activity.Delegate, State: activity.Running}, Input: "claude/m · task"})
			h.Activity(child)
			if got := frame(); !strings.Contains(got, "↻ claude/m: Connection lost. Retry 2 in 4s") || strings.Contains(got, "Reconnecting…") {
				t.Errorf("missing child notice %q", got)
			}
			return answerFor(q, domain.Turn{Status: domain.Completed, Reply: agent.Result{Text: "ok"}}), nil
		})
		if err := c.repl(t.Context(), launch{dir: testProject, prompt: "go", skip: true}, lineinput.New(&in, &logs)); err != nil {
			t.Fatal(err)
		}
	})
}

func TestUnfinishedLineWithoutColor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var in, out, logs lockedBuffer
		c := Client{Out: &out, Err: &logs, ANSI: true, NoColor: true, Interactive: true, Width: func() int { return 60 },
			HasInput: func() bool { return in.String() != "" },
			Raw:      func() (func(), error) { return func() {}, nil }}
		c.API = fakeAPI(func(_ context.Context, q host.Request, h host.Events) (host.Response, error) {
			if q.Op != host.Send {
				return host.Response{}, nil
			}
			h.Started(q.Submit.ThreadID(), q.Submit.Key)
			for _, text := range []string{"first line\nan unfin", "ished"} {
				h.Text(text)
				time.Sleep(busyPollInterval * 3)
				synctest.Wait()
			}
			if got := out.String(); !strings.Contains(got, "an unfin\r\n") || !strings.Contains(got, "an unfinished") {
				t.Errorf("missing unfinished line %q", got)
			}
			return answerFor(q, domain.Turn{Status: domain.Completed, Reply: agent.Result{Text: "ok"}}), nil
		})
		if err := c.repl(t.Context(), launch{dir: testProject, prompt: "go", skip: true}, lineinput.New(&in, &logs)); err != nil {
			t.Fatal(err)
		}
	})
}

// A mode change waits in the queue. Messages typed after it must not reach
// the turn that still runs in the old mode.
func TestNewMessagesStayBehindQueuedCommands(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var in, out, logs lockedBuffer
		c := Client{Out: &out, Err: &logs, ANSI: true, Interactive: true, HasInput: func() bool { return in.String() != "" },
			Raw: func() (func(), error) { return func() {}, nil }}
		var prompts, steered []string
		var thread, run string
		c.API = fakeAPI(func(_ context.Context, q host.Request, h host.Events) (host.Response, error) {
			switch q.Op {
			case host.Status:
				return host.Response{Status: &usecase.ThreadStatus{Thread: domain.Thread{ID: thread, Active: run}, CanSteer: true}}, nil
			case host.Steer:
				steered = append(steered, q.Submit.Text)
				return host.Response{Steered: &host.SteerResult{Thread: thread, Run: run, Key: q.Submit.Key, Delivery: agent.Accepted}}, nil
			case host.Send:
				prompts = append(prompts, q.Submit.Text)
				thread, run = q.Submit.ThreadID(), q.Submit.Key
				if len(prompts) == 1 {
					in.WriteString("one\r/steps\rtwo\r")
				} else {
					h.Started(thread, run)
				}
				if len(prompts) == 2 {
					in.WriteString("three\r")
				}
				time.Sleep(busySteerGrace * 3)
				synctest.Wait()
				if len(prompts) == 2 && !strings.Contains(withoutSGR(out.String()), "↳ 3 queued · three") {
					t.Error("older messages are missing from the queue")
				}
				return answerFor(q, domain.Turn{Status: domain.Completed, Reply: agent.Result{Text: "ok"}}), nil
			}
			return host.Response{}, nil
		})
		if err := c.repl(t.Context(), launch{dir: testProject, prompt: "first", skip: true}, lineinput.New(&in, &logs)); err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(prompts, "|"); got != "first|one|two\nthree" || len(steered) != 0 {
			t.Fatal(prompts, steered)
		}
	})
}

func TestTailCellsKeepsTheEnd(t *testing.T) {
	for _, tc := range []struct {
		in, want string
		width    int
	}{{"abc", "abc", 3}, {"abcd", "…cd", 3}, {"日本語", "…語", 4}, {"日本語", "…", 2}, {"", "", 5}} {
		if got := tailCells(tc.in, tc.width); got != tc.want {
			t.Errorf("tailCells(%q, %d) = %q", tc.in, tc.width, got)
		}
	}
	if got := lineTail(strings.Repeat("あ", 3000) + "\tz"); len(got) > 4100 || strings.Contains(got, "�") || !strings.HasSuffix(got, "あ    z") {
		t.Error(len(got))
	}
}

func TestFailedTurnKeepsQueuedMessagesApart(t *testing.T) {
	for _, raw := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			var in, out, logs lockedBuffer
			c := Client{Out: &out, Err: &logs, HasInput: func() bool { return in.String() != "" }}
			enter := "\n"
			if raw {
				enter = "\r"
				c.ANSI, c.Interactive = true, true
				c.Raw = func() (func(), error) { return func() {}, nil }
			}
			var prompts []string
			c.API = fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
				if q.Op != host.Send {
					return host.Response{}, nil
				}
				prompts = append(prompts, q.Submit.Text)
				if len(prompts) == 1 {
					in.WriteString(strings.ReplaceAll("one\n/steps\ntwo\n", "\n", enter))
					time.Sleep(busyPollInterval * 5)
					synctest.Wait()
					if raw {
						in.WriteString("!\r")
					}
					return host.Response{}, errors.New("rejected")
				}
				return answerFor(q, domain.Turn{Status: domain.Completed, Reply: agent.Result{Text: "ok"}}), nil
			})
			// Without a composer, a failed first turn also ends the session.
			if err := c.repl(t.Context(), launch{dir: testProject, prompt: "first", skip: true}, lineinput.New(&in, &logs)); (err != nil) == raw {
				t.Fatal(err)
			}
			got := strings.Join(prompts, "|")
			if raw && got != "first|one!|two" {
				t.Fatal(got)
			}
			if !raw && !strings.Contains(logs.String(), "Not sent:\none\n/steps\ntwo\n") {
				t.Fatal(got, logs.String())
			}
		})
	}
}
