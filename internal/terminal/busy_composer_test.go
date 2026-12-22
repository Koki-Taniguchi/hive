package terminal

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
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

func TestBusyComposerAutoSteerRespectsEditGraceRecallAndCtrlC(t *testing.T) {
	t.Run("recall within grace edits before steer", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var in, out, logs lockedBuffer
			var mu sync.Mutex
			var sends, steers []string
			var thread, run string
			raw := false
			releaseTurn := make(chan struct{})

			c := Client{
				Out: &out, Err: &logs, ANSI: true, Interactive: true,
				HasInput: func() bool { return in.String() != "" },
				Raw: func() (func(), error) {
					mu.Lock()
					raw = true
					mu.Unlock()
					return func() { mu.Lock(); raw = false; mu.Unlock() }, nil
				},
			}
			c.API = fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
				switch q.Op {
				case host.Send:
					mu.Lock()
					sends = append(sends, q.Submit.Text)
					thread, run = q.Submit.ThreadID(), q.Submit.Key
					th, rk := thread, run
					mu.Unlock()
					h.Started(th, rk)
					<-releaseTurn
					mu.Lock()
					run = ""
					mu.Unlock()
					return answerFor(q, domain.Turn{Status: domain.Completed, Reply: agent.Result{Text: "ok"}}), nil
				case host.Status:
					mu.Lock()
					th, rk := thread, run
					mu.Unlock()
					return host.Response{Status: &usecase.ThreadStatus{
						Thread:   domain.Thread{ID: th, Active: rk},
						CanSteer: rk != "",
					}}, nil
				case host.Steer:
					mu.Lock()
					steers = append(steers, q.Submit.Text)
					mu.Unlock()
					return host.Response{Steered: &host.SteerResult{
						Thread: q.Submit.Thread, Run: q.Key, Key: q.Submit.Key, Delivery: agent.Accepted,
					}}, nil
				}
				return host.Response{}, nil
			})

			done := make(chan error, 1)
			go func() {
				done <- c.repl(t.Context(), launch{dir: testProject, prompt: "first", skip: true}, lineinput.New(&in, &logs))
			}()

			time.Sleep(busyPollInterval * 2)
			synctest.Wait()

			// Queue "typo", then recall within grace period and hold in edit mode past grace.
			in.WriteString("typo\r")
			time.Sleep(busySteerGrace / 2)
			synctest.Wait()
			in.WriteString("\033[A") // Up arrow recalls "typo"
			time.Sleep(busySteerGrace * 2)
			synctest.Wait()
			mu.Lock()
			if len(steers) != 0 {
				t.Fatalf("steered while recalling: %v", steers)
			}
			mu.Unlock()

			// Finish edit and wait past fresh grace period -> edited message gets steered.
			in.WriteString(" fixed\r")
			time.Sleep(busySteerGrace + busySteerProbeGap*2)
			synctest.Wait()
			mu.Lock()
			if !slices.Equal(steers, []string{"typo fixed"}) {
				t.Fatalf("steers = %v, want [typo fixed]", steers)
			}
			mu.Unlock()
			close(releaseTurn)
			synctest.Wait()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(sends, []string{"first"}) || raw {
				t.Fatalf("sends=%v raw=%v", sends, raw)
			}
			if !strings.Contains(withoutSGR(out.String()+logs.String()), "steered: typo fixed") {
				t.Fatalf("missing steered notice: out=%q logs=%q", out.String(), logs.String())
			}
		})
	})

	t.Run("ctrl+c after steer replays only remaining unsteered items", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var in, out, logs lockedBuffer
			var mu sync.Mutex
			var sends, steers []string
			var thread, run string
			raw := false

			c := Client{
				Out: &out, Err: &logs, ANSI: true, Interactive: true,
				HasInput: func() bool { return in.String() != "" },
				Raw: func() (func(), error) {
					mu.Lock()
					raw = true
					mu.Unlock()
					return func() { mu.Lock(); raw = false; mu.Unlock() }, nil
				},
			}
			c.API = fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
				switch q.Op {
				case host.Stop:
					return host.Response{}, context.Canceled
				case host.Send:
					mu.Lock()
					sends = append(sends, q.Submit.Text)
					n := len(sends)
					thread, run = q.Submit.ThreadID(), q.Submit.Key
					th, rk := thread, run
					mu.Unlock()
					h.Started(th, rk)
					if n == 1 {
						in.WriteString("already steered\r")
						time.Sleep(busySteerGrace + busySteerProbeGap*2)
						synctest.Wait()
						in.WriteString("replay me\r")
						time.Sleep(busyPollInterval * 2)
						synctest.Wait()
						in.WriteString("\003")
						<-ctx.Done()
						mu.Lock()
						run = ""
						mu.Unlock()
						return host.Response{}, context.Canceled
					}
					mu.Lock()
					run = ""
					mu.Unlock()
					return answerFor(q, domain.Turn{Status: domain.Completed, Reply: agent.Result{Text: "done"}}), nil
				case host.Status:
					mu.Lock()
					th, rk := thread, run
					mu.Unlock()
					return host.Response{Status: &usecase.ThreadStatus{
						Thread:   domain.Thread{ID: th, Active: rk},
						CanSteer: rk != "",
					}}, nil
				case host.Steer:
					mu.Lock()
					steers = append(steers, q.Submit.Text)
					mu.Unlock()
					return host.Response{Steered: &host.SteerResult{
						Thread: q.Submit.Thread, Run: q.Key, Key: q.Submit.Key, Delivery: agent.Accepted,
					}}, nil
				}
				return host.Response{}, nil
			})

			if err := c.repl(t.Context(), launch{dir: testProject, prompt: "first", skip: true}, lineinput.New(&in, &logs)); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(steers, []string{"already steered"}) {
				t.Fatalf("steers = %v", steers)
			}
			if !slices.Equal(sends, []string{"first", "replay me"}) || raw {
				t.Fatalf("sends = %v, raw = %v", sends, raw)
			}
		})
	})

	t.Run("follow auto-steers into exact followed run", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var in, out, logs lockedBuffer
			var mu sync.Mutex
			var steers []string
			raw := false
			releaseFollow := make(chan struct{})
			followStarted := make(chan struct{})

			selected := domain.Thread{ID: "th-follow", Active: "run-9", Project: testProject}
			c := Client{
				Out: &out, Err: &logs, ANSI: true, Interactive: true,
				HasInput: func() bool { return in.String() != "" },
				Raw: func() (func(), error) {
					mu.Lock()
					raw = true
					mu.Unlock()
					return func() { mu.Lock(); raw = false; mu.Unlock() }, nil
				},
			}
			c.API = fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
				switch q.Op {
				case host.Status:
					return host.Response{Status: &usecase.ThreadStatus{
						Thread:   selected,
						CanSteer: true,
					}}, nil
				case host.Follow:
					close(followStarted)
					<-releaseFollow
					return answerFor(q, domain.Turn{Status: domain.Completed, Reply: agent.Result{Text: "followed"}}), nil
				case host.Steer:
					if q.Submit.Thread != "th-follow" || q.Key != "run-9" {
						t.Errorf("wrong steer target: %+v", q)
					}
					mu.Lock()
					steers = append(steers, q.Submit.Text)
					mu.Unlock()
					return host.Response{Steered: &host.SteerResult{
						Thread: q.Submit.Thread, Run: q.Key, Key: q.Submit.Key, Delivery: agent.Accepted,
					}}, nil
				}
				return host.Response{}, nil
			})

			done := make(chan error, 1)
			go func() {
				in.WriteString("/follow\r")
				done <- c.repl(t.Context(), launch{dir: testProject, selected: selected, skip: true}, lineinput.New(&in, &logs))
			}()

			<-followStarted
			in.WriteString("nudge followed run\r")
			time.Sleep(busySteerGrace + busySteerProbeGap*2)
			synctest.Wait()
			close(releaseFollow)
			synctest.Wait()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(steers, []string{"nudge followed run"}) || raw {
				t.Fatalf("steers=%v raw=%v", steers, raw)
			}
		})
	})

	t.Run("approval pauses auto-steer and rejected steer restores composer queue", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var in, out, logs lockedBuffer
			var mu sync.Mutex
			var sends, steers []string
			var thread, run string
			raw := false
			approvalOpen := make(chan struct{})
			approvalDone := make(chan struct{})
			waitingFor := ""

			c := Client{
				Out: &out, Err: &logs, ANSI: true, Interactive: true,
				HasInput: func() bool { return in.String() != "" },
				Raw: func() (func(), error) {
					mu.Lock()
					raw = true
					mu.Unlock()
					return func() { mu.Lock(); raw = false; mu.Unlock() }, nil
				},
			}
			c.API = fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
				switch q.Op {
				case host.Send:
					mu.Lock()
					sends = append(sends, q.Submit.Text)
					n := len(sends)
					thread, run = q.Submit.ThreadID(), q.Submit.Key
					th, rk := thread, run
					mu.Unlock()
					h.Started(th, rk)
					if n == 1 {
						// Queue a message, then immediately enter approval.
						in.WriteString("wait approval\r")
						time.Sleep(busyPollInterval * 2)
						synctest.Wait()
						mu.Lock()
						waitingFor = "approval"
						mu.Unlock()
						dec := h.Confirm(ctx, agent.Approval{Run: rk, Action: "shell ls"})
						mu.Lock()
						waitingFor = ""
						mu.Unlock()
						if !dec.Allow {
							t.Error("expected approval allow")
						}
						// Wait past grace so steer attempts and gets rejected -> restores queue in composer.
						time.Sleep(busySteerGrace + busySteerProbeGap*2)
						synctest.Wait()
						mu.Lock()
						run = ""
						mu.Unlock()
					}
					return answerFor(q, domain.Turn{Status: domain.Completed, Reply: agent.Result{Text: "ok"}}), nil
				case host.Status:
					mu.Lock()
					th, rk, wf := thread, run, waitingFor
					mu.Unlock()
					return host.Response{Status: &usecase.ThreadStatus{
						Thread:     domain.Thread{ID: th, Active: rk},
						CanSteer:   rk != "" && wf == "",
						WaitingFor: wf,
					}}, nil
				case host.Steer:
					mu.Lock()
					steers = append(steers, q.Submit.Text)
					mu.Unlock()
					return host.Response{Steered: &host.SteerResult{
						Thread: q.Submit.Thread, Run: q.Key, Key: q.Submit.Key, Delivery: agent.Rejected,
					}}, nil
				}
				return host.Response{}, nil
			})

			lr := lineinput.New(&in, &logs)
			ed := &lineinput.Editor{Reader: lr, Raw: c.Raw, Out: c.Out, ANSI: true, Chrome: true}
			turn := c.withComposer(ed)
			ev, ctrl := turn.startBusyQueueWithOptions(t.Context(), lr, host.Events{
				Confirm: func(ctx context.Context, _ agent.Approval) agent.Decision {
					close(approvalOpen)
					<-approvalDone
					return agent.Decision{Allow: true}
				},
			}, nil, busyQueueOptions{allowSteer: true})

			done := make(chan struct{})
			go func() {
				defer close(done)
				_, _ = c.API.Call(t.Context(), host.Request{Op: host.Send, Submit: usecase.Submit{Key: "r1", Project: testProject, Text: "first"}}, ev)
			}()

			<-approvalOpen
			// Even well past grace, approval pause must prevent steering.
			time.Sleep(busySteerGrace * 2)
			synctest.Wait()
			mu.Lock()
			if len(steers) != 0 {
				t.Fatalf("steered during approval: %v", steers)
			}
			mu.Unlock()
			close(approvalDone)
			<-done
			rem := ctrl.stop()
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(steers, []string{"wait approval"}) {
				t.Fatalf("expected one steer attempt after approval, got %v", steers)
			}
			if !slices.Equal(rem, []string{"wait approval"}) || raw {
				t.Fatalf("expected rejected item restored to queue: rem=%v raw=%v", rem, raw)
			}
		})
	})
}
