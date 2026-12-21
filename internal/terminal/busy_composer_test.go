package terminal

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
)

func (b *lockedBuffer) Read(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Read(p)
}

func (b *lockedBuffer) WriteString(s string) (int, error) { return b.Write([]byte(s)) }

func (b *lockedBuffer) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Reset()
}

func TestRunningComposerSendsOnlyConfirmedMessages(t *testing.T) {
	for _, tc := range []struct {
		name, keystrokes, want string
		stop                   bool
	}{
		{"normal", "one\rtwo\r", "one\ntwo", false},
		{"interrupt", "one\rtwo\r", "one\ntwo", true},
		{"no queue", "", "", true},
		{"discard newest", "one\rtwo\r", "one", true},
		{"edit newest", "one\rtwo\r", "one\ntwo!", true},
		{"burst", "one\rtwo\r", "one\ntwo", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var in, out, logs lockedBuffer
				var prompts []string
				stops := 0
				var thread, key string
				raw := false
				c := Client{Out: &out, Err: &logs, ANSI: true, Interactive: true, HasInput: func() bool { return in.String() != "" },
					Raw: func() (func(), error) {
						if raw {
							t.Error("double raw mode")
						}
						raw = true
						return func() { raw = false }, nil
					}}
				c.API = fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
					switch q.Op {
					case host.Stop:
						if q.Thread != thread || q.Key != key {
							t.Errorf("stop targets %q %q", q.Thread, q.Key)
						}
						stops++
						return host.Response{}, context.Canceled
					case host.Send:
						prompts = append(prompts, q.Submit.Text)
						if !raw {
							t.Error("input not live during send")
						}
						h.Started(q.Submit.ThreadID(), q.Submit.Key)
						if len(prompts) == 1 {
							thread, key = q.Submit.ThreadID(), q.Submit.Key
							h.Text("first line\n")
							in.WriteString(tc.keystrokes + "draft本\033[D")
							if tc.name == "edit newest" {
								in.WriteString("\033[A!\r")
							}
							if tc.name == "discard newest" {
								in.WriteString("\033[A\033")
							}
							if tc.name != "burst" {
								time.Sleep(busyPollInterval * 3)
								synctest.Wait()
								frame := withoutSGR(out.String())
								if !strings.Contains(frame, "running › draft本") || !strings.Contains(frame, "first line") {
									t.Errorf("missing running input or output %q", frame)
								}
							}
							if tc.stop {
								in.WriteString("\003")
								select {
								case <-ctx.Done():
								case <-time.After(4 * time.Second):
									t.Error("raw Ctrl+C did not stop turn")
								}
								return host.Response{}, context.Canceled
							}
						} else {
							if q.Submit.Thread != thread {
								t.Errorf("follow-up thread = %q, want %q", q.Submit.Thread, thread)
							}
							if !strings.Contains(withoutSGR(out.String()), "running › draft本") {
								t.Error("lost draft during replay")
							}
						}
						return answerFor(q, domain.Turn{Status: domain.Completed, Reply: agent.Result{Text: "ok"}}), nil
					}
					return host.Response{}, nil
				})
				if err := c.repl(t.Context(), launch{dir: testProject, prompt: "first", skip: true}, lineinput.New(&in, &logs)); err != nil {
					t.Fatal(err)
				}
				want := []string{"first"}
				if tc.want != "" {
					want = append(want, tc.want)
				}
				if !slices.Equal(prompts, want) || tc.stop != (stops == 1) || raw {
					t.Fatalf("prompts = %q, stops = %d, raw = %v, log = %q", prompts, stops, raw, logs.String())
				}
				if frame := withoutSGR(out.String()); !strings.Contains(frame, "› draft本") || !strings.Contains(frame, "hive --resume "+thread) {
					t.Fatalf("draft/thread lost %q", frame)
				}
			})
		})
	}
}

func TestBusyComposerPausesAndBatches(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var in, out lockedBuffer
		width, raw := 70, false
		resize := make(chan struct{}, 1)
		c := Client{ANSI: true, NoColor: true, Out: &out, Err: &out, Resize: resize, HasInput: func() bool { return in.String() != "" }, Width: func() int { return width },
			Raw: func() (func(), error) { raw = true; return func() { raw = false }, nil }}
		lr := lineinput.New(&in, &out)
		ed := &lineinput.Editor{Reader: lr, Raw: c.Raw, Out: c.Out, ANSI: true, Chrome: true}
		c = c.withComposer(ed)
		input := func(context.Context, agent.Question) []string {
			if raw {
				t.Error("approval shares raw mode")
			}
			time.Sleep(busyPollInterval * 3)
			if !strings.HasSuffix(out.String(), "partial\n") {
				t.Error("pending output was lost")
			}
			return []string{"ok"}
		}
		ev, stop := c.startBusyQueue(t.Context(), lr, host.Events{Input: input, Confirm: func(context.Context, agent.Approval) agent.Decision {
			return agent.Decision{Allow: !raw}
		}}, nil)
		out.Reset()
		for range 20 {
			fmt.Fprint(c.Out, "delta")
			fmt.Fprintln(c.Out, "!")
		}
		fmt.Fprint(c.Err, "partial")
		in.WriteString("abc")
		time.Sleep(2 * busyPollInterval)
		synctest.Wait()
		if got := withoutSGR(out.String()); strings.Count(got, "delta!") != 20 || strings.Count(got, "running › abc") != 1 {
			t.Fatalf("failed to batch frame %q", got)
		}
		if got := ev.Input(t.Context(), agent.Question{}); !slices.Equal(got, []string{"ok"}) || !raw {
			t.Fatal(got, raw)
		}
		if !ev.Confirm(t.Context(), agent.Approval{}).Allow || !raw {
			t.Fatal("confirm did not pause/resume")
		}
		out.Reset()
		width = 21
		resize <- struct{}{}
		time.Sleep(2 * busyPollInterval)
		synctest.Wait()
		if got := withoutSGR(out.String()); !strings.Contains(got, strings.Repeat("─", width)) || !strings.Contains(got, "running › abc") {
			t.Fatalf("resize lost draft %q", got)
		}
		if got := stop(); len(got) > 0 || raw {
			t.Fatal(got, raw)
		}
		in.WriteString("!\r")
		if got, err := ed.Edit(t.Context(), "> "); err != nil || got != "abc!" {
			t.Fatal(got, err)
		}
		c = Client{ANSI: true, Out: io.Discard, Err: io.Discard, HasInput: func() bool { return true }, Raw: func() (func(), error) { return nil, errors.New("no tty") }}
		ed.Raw = c.Raw
		if c.withComposer(ed).composer() != nil {
			t.Fatal("enabled after failed raw mode")
		}
	})
}
