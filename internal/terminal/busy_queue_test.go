package terminal

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

type chanLineReader struct {
	mu    sync.Mutex
	lines []string
	ch    chan string
}

func newChanLineReader() *chanLineReader {
	return &chanLineReader{ch: make(chan string, 16)}
}

func (r *chanLineReader) push(line string) {
	r.mu.Lock()
	r.lines = append(r.lines, line)
	r.mu.Unlock()
	r.ch <- line
}

func (r *chanLineReader) hasInput() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.lines) > 0
}

func (r *chanLineReader) ReadLine(ctx context.Context) (string, error) {
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case line, ok := <-r.ch:
		if !ok {
			return "", io.EOF
		}
		r.mu.Lock()
		if len(r.lines) > 0 {
			r.lines = r.lines[1:]
		}
		r.mu.Unlock()
		return line, nil
	}
}

func (r *chanLineReader) close() { close(r.ch) }

func TestQueueWhileBusyAndCtrlCImmediatelyReplaysQueuedMessages(t *testing.T) {
	reader := newChanLineReader()
	interrupts := make(chan struct{}, 2)
	turn1Started := make(chan struct{})
	turn2Received := make(chan string, 1)

	var mu sync.Mutex
	var prompts []string
	callCount := 0

	api := fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
		switch q.Op {
		case host.Send:
			mu.Lock()
			callCount++
			n := callCount
			prompts = append(prompts, q.Submit.Text)
			mu.Unlock()
			if h.Started != nil {
				h.Started("th-1", q.Submit.Key)
			}
			if n == 1 {
				close(turn1Started)
				<-ctx.Done()
				return host.Response{}, context.Canceled
			}
			turn2Received <- q.Submit.Text
			return answerFor(q, domain.Turn{Status: domain.Completed, Reply: agent.Result{Text: "replayed ok"}}), nil
		case host.Stop:
			return host.Response{}, context.Canceled
		}
		return host.Response{}, nil
	})

	var out, errBuf bytes.Buffer
	c := Client{
		API:        api,
		Out:        &out,
		Err:        &errBuf,
		Interrupts: interrupts,
		HasInput:   reader.hasInput,
	}

	done := make(chan error, 1)
	go func() {
		done <- c.repl(context.Background(), launch{dir: testProject, prompt: "slow turn"}, reader)
	}()

	// Wait for turn 1 to start, then queue two messages mid-turn.
	<-turn1Started
	reader.push("follow-up one")
	reader.push("follow-up two")

	// Wait until the busy queue has consumed both lines.
	deadline := time.Now().Add(2 * time.Second)
	for reader.hasInput() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if reader.hasInput() {
		t.Fatal("busy queue did not consume queued messages in time")
	}

	// Send Ctrl+C to stop turn 1 -> queued messages must immediately replay as turn 2!
	interrupts <- struct{}{}

	select {
	case got := <-turn2Received:
		if got != "follow-up one\nfollow-up two" {
			t.Fatalf("replayed prompt = %q, want %q", got, "follow-up one\nfollow-up two")
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for queued messages to replay; err=%s", errBuf.String())
	}

	reader.push("/quit")
	if err := <-done; err != nil {
		t.Fatalf("repl returned error: %v", err)
	}
	if !strings.Contains(errBuf.String(), "queued (1): follow-up one") ||
		!strings.Contains(errBuf.String(), "queued (2): follow-up two") ||
		!strings.Contains(errBuf.String(), "Stopped current turn — sending 2 queued message(s)") {
		t.Fatalf("unexpected stderr:\n%s", errBuf.String())
	}
}

func TestBusyQueueAutoDispatchesAfterNormalCompletionAndPausesForApproval(t *testing.T) {
	reader := newChanLineReader()
	turn1Started := make(chan struct{})
	turn1Release := make(chan struct{})
	turn2Received := make(chan string, 1)

	var callCount int
	var mu sync.Mutex
	api := fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
		if q.Op == host.Send {
			mu.Lock()
			callCount++
			n := callCount
			mu.Unlock()
			if n == 1 {
				close(turn1Started)
				<-turn1Release
				return answerFor(q, domain.Turn{Status: domain.Completed, Reply: agent.Result{Text: "first done"}}), nil
			}
			turn2Received <- q.Submit.Text
			return answerFor(q, domain.Turn{Status: domain.Completed, Reply: agent.Result{Text: "second done"}}), nil
		}
		return host.Response{}, nil
	})

	var out, errBuf bytes.Buffer
	c := Client{API: api, Out: &out, Err: &errBuf, HasInput: reader.hasInput}

	done := make(chan error, 1)
	go func() {
		done <- c.repl(context.Background(), launch{dir: testProject, prompt: "first"}, reader)
	}()

	<-turn1Started
	reader.push("next after done")
	deadline := time.Now().Add(2 * time.Second)
	for reader.hasInput() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	close(turn1Release)

	select {
	case got := <-turn2Received:
		if got != "next after done" {
			t.Fatalf("turn 2 prompt = %q, want %q", got, "next after done")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for auto-dispatched queued turn")
	}

	reader.push("/quit")
	if err := <-done; err != nil {
		t.Fatalf("repl failed: %v", err)
	}

	// Verify pause/resume around Confirm & Input wrappers and lineinput.Reader buffered check.
	lr := lineinput.New(strings.NewReader("y\n"), &errBuf)
	var confirmed, asked bool
	ev, stop := c.startBusyQueue(context.Background(), lr, host.Events{
		Confirm: func(_ context.Context, _ agent.Approval) agent.Decision {
			confirmed = true
			return agent.Decision{Allow: true}
		},
		Input: func(_ context.Context, _ agent.Question) []string {
			asked = true
			return []string{"ok"}
		},
	}, nil)
	ev.Confirm(context.Background(), agent.Approval{})
	ev.Input(context.Background(), agent.Question{})
	_ = stop()
	if !confirmed || !asked {
		t.Fatalf("expected confirm/input callbacks to execute: confirmed=%v asked=%v", confirmed, asked)
	}
}

func TestClassifySteerResult(t *testing.T) {
	req := host.Request{Op: host.Steer, Key: "run-1", Submit: usecase.Submit{Thread: "th-1", Key: "k1", Text: "hi"}}
	steered := func(d agent.Delivery) host.Response {
		return host.Response{Steered: &host.SteerResult{Thread: "th-1", Run: "run-1", Key: "k1", Delivery: d}}
	}
	for _, tc := range []struct {
		name string
		res  host.Response
		err  error
		want steerOutcome
	}{
		{"accepted", steered(agent.Accepted), nil, steerDelivered},
		{"queued", steered(agent.Queued), nil, steerDelivered},
		{"rejected", steered(agent.Rejected), nil, steerRejected},
		{"unknown", steered(agent.Unknown), nil, steerUncertain},
		{"pending", steered(agent.Pending), nil, steerUncertain},
		{"empty response", host.Response{}, nil, steerUncertain},
		{"local rejected with err", steered(agent.Rejected), errors.New("closed"), steerRejected},
		{"busy sentinel", host.Response{}, usecase.ErrSteerBusy, steerRetryLater},
		{"busy ipc string", host.Response{}, errors.New(usecase.ErrSteerBusy.Error()), steerRetryLater},
		{"unavailable ipc string", host.Response{}, errors.New(usecase.ErrSteerUnavailable.Error()), steerRetryLater},
		{"stale ipc string", host.Response{}, errors.New(domain.ErrStale.Error()), steerRejected},
		{"limit ipc string", host.Response{}, errors.New(domain.ErrSteerLimit.Error()), steerRejected},
		{"attachment err", host.Response{}, usecase.ErrAttachmentDelivery, steerRejected},
		{"provider closed ipc string", host.Response{}, errors.New(providerSteerClosedErr), steerRejected},
		{"transport lost", host.Response{}, errors.New("server connection lost"), steerUncertain},
		{"context deadline", host.Response{}, context.DeadlineExceeded, steerUncertain},
	} {
		if got := classifySteerResult(req, tc.res, tc.err); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestBusyQueueAutoSteersIntoActiveRunAndPreventsDoubleSend(t *testing.T) {
	for _, tc := range []struct {
		provider string
		delivery agent.Delivery
	}{
		{"codex", agent.Accepted},
		{"pi", agent.Queued},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				reader := newChanLineReader()
				var mu sync.Mutex
				var sends, steers []string
				var activeThread, activeRun string
				var statusCalls int
				readyToSteer := false
				releaseTurn := make(chan struct{})

				api := fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
					switch q.Op {
					case host.Send:
						mu.Lock()
						sends = append(sends, q.Submit.Text)
						activeThread = "th-1"
						activeRun = q.Submit.Key
						mu.Unlock()
						if h.Started != nil {
							h.Started("th-1", q.Submit.Key)
						}
						<-releaseTurn
						mu.Lock()
						activeRun = ""
						mu.Unlock()
						return answerFor(q, domain.Turn{Status: domain.Completed, Reply: agent.Result{Text: "done"}}), nil
					case host.Status:
						mu.Lock()
						statusCalls++
						canSteer := readyToSteer && activeRun != ""
						run := activeRun
						mu.Unlock()
						return host.Response{Status: &usecase.ThreadStatus{
							Thread:   domain.Thread{ID: q.Thread, Active: run, Target: policy.Target{Provider: tc.provider}},
							CanSteer: canSteer,
						}}, nil
					case host.Steer:
						mu.Lock()
						if q.Submit.Thread != activeThread || q.Key != activeRun {
							mu.Unlock()
							return host.Response{}, domain.ErrStale
						}
						steers = append(steers, q.Submit.Text)
						mu.Unlock()
						return host.Response{Steered: &host.SteerResult{
							Thread: q.Submit.Thread, Run: q.Key, Key: q.Submit.Key, Delivery: tc.delivery,
						}}, nil
					}
					return host.Response{}, nil
				})

				var out, errBuf lockedBuffer
				c := Client{
					API:      api,
					Out:      &out,
					Err:      &errBuf,
					ANSI:     true,
					HasInput: reader.hasInput,
					Capabilities: func(name string) agent.Capabilities {
						return agent.Capabilities{Steer: name == "codex" || name == "pi"}
					},
				}

				done := make(chan error, 1)
				go func() {
					done <- c.repl(t.Context(), launch{dir: testProject, provider: tc.provider, prompt: "first"}, reader)
				}()

				time.Sleep(busyPollInterval * 2)
				synctest.Wait()

				longMsg := strings.Repeat("x", 90)
				reader.push("check edge cases")
				reader.push(longMsg)

				// Before grace period elapses, nothing should be steered yet.
				time.Sleep(busySteerGrace / 2)
				synctest.Wait()
				mu.Lock()
				if len(steers) != 0 {
					t.Fatalf("steered before edit grace period: %v", steers)
				}
				mu.Unlock()

				// Advance past grace while provider is still starting (CanSteer=false).
				time.Sleep(busySteerGrace)
				synctest.Wait()
				mu.Lock()
				if len(steers) != 0 || statusCalls == 0 {
					t.Fatalf("expected status probe without steer while CanSteer=false: steers=%v calls=%d", steers, statusCalls)
				}
				readyToSteer = true
				mu.Unlock()

				// Next probe interval picks up both items in strict FIFO order.
				time.Sleep(busySteerProbeGap * 3)
				synctest.Wait()
				close(releaseTurn)
				synctest.Wait()

				reader.push("/quit")
				if err := <-done; err != nil {
					t.Fatalf("repl error: %v", err)
				}

				mu.Lock()
				defer mu.Unlock()
				if !slices.Equal(sends, []string{"first"}) {
					t.Fatalf("expected no duplicate follow-up Send, got sends=%v", sends)
				}
				if !slices.Equal(steers, []string{"check edge cases", longMsg}) {
					t.Fatalf("steers = %v, want FIFO both items", steers)
				}
				if !strings.Contains(errBuf.String(), "steered: check edge cases") || !strings.Contains(errBuf.String(), "…") {
					t.Fatalf("expected steer notice in stderr:\n%s", errBuf.String())
				}
			})
		})
	}
}

func TestBusyQueueAutoSteerFallbacksAndGuards(t *testing.T) {
	t.Run("unsupported provider stops probing and falls back", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			reader := newChanLineReader()
			var mu sync.Mutex
			var sends []string
			var statusCalls int
			releaseTurn := make(chan struct{})

			api := fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
				switch q.Op {
				case host.Send:
					mu.Lock()
					sends = append(sends, q.Submit.Text)
					n := len(sends)
					mu.Unlock()
					if h.Started != nil {
						h.Started("th-claude", q.Submit.Key)
					}
					if n == 1 {
						<-releaseTurn
					}
					return answerFor(q, domain.Turn{Status: domain.Completed, Reply: agent.Result{Text: "ok"}}), nil
				case host.Status:
					mu.Lock()
					statusCalls++
					mu.Unlock()
					return host.Response{Status: &usecase.ThreadStatus{
						Thread:   domain.Thread{ID: q.Thread, Active: "run-1", Target: policy.Target{Provider: "claude"}},
						CanSteer: false,
					}}, nil
				case host.Steer:
					t.Error("unexpected steer call for claude")
				}
				return host.Response{}, nil
			})

			var out, errBuf lockedBuffer
			c := Client{
				API:      api,
				Out:      &out,
				Err:      &errBuf,
				HasInput: reader.hasInput,
				Capabilities: func(name string) agent.Capabilities {
					return agent.Capabilities{Steer: name == "codex" || name == "pi"}
				},
			}
			// Use deterministic run key via startBusyQueueWithOptions.
			ev, ctrl := c.startBusyQueueWithOptions(t.Context(), reader, host.Events{}, nil, busyQueueOptions{allowSteer: true})
			ev.Started("th-claude", "run-1")
			reader.push("follow up")
			time.Sleep(busySteerGrace + busySteerProbeGap*4)
			synctest.Wait()
			remaining := ctrl.stop()
			close(releaseTurn)
			if !slices.Equal(remaining, []string{"follow up"}) {
				t.Fatalf("remaining = %v, want [follow up]", remaining)
			}
			mu.Lock()
			if statusCalls != 1 {
				t.Fatalf("expected exactly 1 status probe before short-circuiting claude, got %d", statusCalls)
			}
			mu.Unlock()
		})
	})

	t.Run("definite reject restores FIFO and busy retries with same key", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			reader := newChanLineReader()
			var mu sync.Mutex
			var steerKeys []string
			var attempts int

			api := fakeAPI(func(ctx context.Context, q host.Request, _ host.Events) (host.Response, error) {
				switch q.Op {
				case host.Status:
					return host.Response{Status: &usecase.ThreadStatus{
						Thread:   domain.Thread{ID: "th-1", Active: "run-1", Target: policy.Target{Provider: "codex"}},
						CanSteer: true,
					}}, nil
				case host.Steer:
					mu.Lock()
					attempts++
					n := attempts
					steerKeys = append(steerKeys, q.Submit.Key+":"+q.Submit.Text)
					mu.Unlock()
					switch n {
					case 1:
						return host.Response{}, errors.New(usecase.ErrSteerBusy.Error())
					case 2:
						return host.Response{Steered: &host.SteerResult{Thread: "th-1", Run: "run-1", Key: q.Submit.Key, Delivery: agent.Accepted}}, nil
					default:
						return host.Response{Steered: &host.SteerResult{Thread: "th-1", Run: "run-1", Key: q.Submit.Key, Delivery: agent.Rejected}}, nil
					}
				}
				return host.Response{}, nil
			})

			var errBuf lockedBuffer
			c := Client{API: api, Err: &errBuf, HasInput: reader.hasInput}
			ev, ctrl := c.startBusyQueueWithOptions(t.Context(), reader, host.Events{}, nil, busyQueueOptions{allowSteer: true})
			ev.Started("th-1", "run-1")
			reader.push("first")
			reader.push("second")
			reader.push("third")
			time.Sleep(busySteerGrace + busySteerProbeGap*4)
			synctest.Wait()
			remaining := ctrl.stop()
			steered := ctrl.steered()

			mu.Lock()
			defer mu.Unlock()
			if len(steerKeys) < 3 || steerKeys[0] != steerKeys[1] {
				t.Fatalf("expected busy retry to reuse identical steer key: %v", steerKeys)
			}
			if !slices.Equal(steered, []string{"first"}) {
				t.Fatalf("steered = %v, want [first]", steered)
			}
			if !slices.Equal(remaining, []string{"second", "third"}) {
				t.Fatalf("remaining = %v, want [second third] in FIFO order", remaining)
			}
		})
	})

	t.Run("stale disables old run and fallback run steers cleanly", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			reader := newChanLineReader()
			var mu sync.Mutex
			activeRun := "run-1"
			var steeredRuns []string

			api := fakeAPI(func(ctx context.Context, q host.Request, _ host.Events) (host.Response, error) {
				mu.Lock()
				cur := activeRun
				mu.Unlock()
				switch q.Op {
				case host.Status:
					return host.Response{Status: &usecase.ThreadStatus{
						Thread:   domain.Thread{ID: "th-1", Active: cur, Target: policy.Target{Provider: "codex"}},
						CanSteer: true,
					}}, nil
				case host.Steer:
					if q.Key == "run-1" {
						return host.Response{}, errors.New(domain.ErrStale.Error())
					}
					mu.Lock()
					steeredRuns = append(steeredRuns, q.Key+":"+q.Submit.Text)
					mu.Unlock()
					return host.Response{Steered: &host.SteerResult{Thread: "th-1", Run: q.Key, Key: q.Submit.Key, Delivery: agent.Accepted}}, nil
				}
				return host.Response{}, nil
			})

			var errBuf lockedBuffer
			c := Client{API: api, Err: &errBuf, HasInput: reader.hasInput}
			ev, ctrl := c.startBusyQueueWithOptions(t.Context(), reader, host.Events{}, nil, busyQueueOptions{allowSteer: true})
			ev.Started("th-1", "run-1")
			reader.push("carry over")
			time.Sleep(busySteerGrace + busySteerProbeGap*2)
			synctest.Wait()

			// Simulate fallback switching to run-2.
			mu.Lock()
			activeRun = "run-2"
			mu.Unlock()
			ev.Started("th-1", "run-2")
			time.Sleep(busySteerProbeGap * 2)
			synctest.Wait()

			if rem := ctrl.stop(); len(rem) != 0 {
				t.Fatalf("expected item steered into fallback run, remaining=%v", rem)
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(steeredRuns, []string{"run-2:carry over"}) {
				t.Fatalf("steeredRuns = %v", steeredRuns)
			}
		})
	})

	t.Run("uncertain delivery does not replay and warns", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			reader := newChanLineReader()
			api := fakeAPI(func(ctx context.Context, q host.Request, _ host.Events) (host.Response, error) {
				switch q.Op {
				case host.Status:
					return host.Response{Status: &usecase.ThreadStatus{
						Thread:   domain.Thread{ID: "th-1", Active: "run-1"},
						CanSteer: true,
					}}, nil
				case host.Steer:
					return host.Response{Steered: &host.SteerResult{Thread: "th-1", Run: "run-1", Key: q.Submit.Key, Delivery: agent.Unknown}}, nil
				}
				return host.Response{}, nil
			})

			var errBuf lockedBuffer
			c := Client{API: api, Err: &errBuf, HasInput: reader.hasInput}
			ev, ctrl := c.startBusyQueueWithOptions(t.Context(), reader, host.Events{}, nil, busyQueueOptions{allowSteer: true})
			ev.Started("th-1", "run-1")
			reader.push("do not duplicate")
			time.Sleep(busySteerGrace + busySteerProbeGap*2)
			synctest.Wait()
			remaining := ctrl.stop()
			if len(remaining) != 0 {
				t.Fatalf("uncertain delivery must not replay, got remaining=%v", remaining)
			}
			if !strings.Contains(errBuf.String(), "steer delivery uncertain: do not duplicate") {
				t.Fatalf("missing uncertain warning:\n%s", errBuf.String())
			}
		})
	})

	t.Run("slash commands, plan guard, busy=queue, pause and stop grace", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			// 1. Slash command blocks FIFO auto-steer.
			reader := newChanLineReader()
			var steerCalls atomic.Int32
			api := fakeAPI(func(ctx context.Context, q host.Request, _ host.Events) (host.Response, error) {
				switch q.Op {
				case host.Status:
					return host.Response{Status: &usecase.ThreadStatus{
						Thread:   domain.Thread{ID: "th-1", Active: "run-1", Plan: false},
						CanSteer: true,
					}}, nil
				case host.Steer:
					steerCalls.Add(1)
					return host.Response{Steered: &host.SteerResult{Thread: "th-1", Run: "run-1", Key: q.Submit.Key, Delivery: agent.Accepted}}, nil
				}
				return host.Response{}, nil
			})
			c := Client{API: api, Err: io.Discard, HasInput: reader.hasInput}
			ev, ctrl := c.startBusyQueueWithOptions(t.Context(), reader, host.Events{}, nil, busyQueueOptions{allowSteer: true})
			ev.Started("th-1", "run-1")
			reader.push("/status")
			reader.push("after slash")
			time.Sleep(busySteerGrace + busySteerProbeGap*2)
			synctest.Wait()
			if rem := ctrl.stop(); !slices.Equal(rem, []string{"/status", "after slash"}) || steerCalls.Load() != 0 {
				t.Fatalf("slash FIFO violated: rem=%v steerCalls=%d", rem, steerCalls.Load())
			}

			// 2. Plan mode refuses steering a non-plan run.
			reader2 := newChanLineReader()
			c2 := Client{API: api, Err: io.Discard, HasInput: reader2.hasInput}
			ev2, ctrl2 := c2.startBusyQueueWithOptions(t.Context(), reader2, host.Events{}, nil, busyQueueOptions{allowSteer: true, planMode: true})
			ev2.Started("th-1", "run-1")
			reader2.push("normal msg")
			time.Sleep(busySteerGrace + busySteerProbeGap*2)
			synctest.Wait()
			if rem := ctrl2.stop(); !slices.Equal(rem, []string{"normal msg"}) || steerCalls.Load() != 0 {
				t.Fatalf("plan guard failed: rem=%v steerCalls=%d", rem, steerCalls.Load())
			}

			// 3. allowSteer=false (/busy queue) skips steering completely.
			reader3 := newChanLineReader()
			c3 := Client{API: api, Err: io.Discard, HasInput: reader3.hasInput}
			ev3, ctrl3 := c3.startBusyQueueWithOptions(t.Context(), reader3, host.Events{}, nil, busyQueueOptions{allowSteer: false})
			ev3.Started("th-1", "run-1")
			reader3.push("queued only")
			time.Sleep(busySteerGrace + busySteerProbeGap*2)
			synctest.Wait()
			if rem := ctrl3.stop(); !slices.Equal(rem, []string{"queued only"}) || steerCalls.Load() != 0 {
				t.Fatalf("allowSteer=false failed: rem=%v steerCalls=%d", rem, steerCalls.Load())
			}

			// 4. Hung in-flight steer is canceled after busySteerStopGrace without deadlock or replay.
			steerEntered := make(chan struct{})
			hungAPI := fakeAPI(func(ctx context.Context, q host.Request, _ host.Events) (host.Response, error) {
				switch q.Op {
				case host.Status:
					return host.Response{Status: &usecase.ThreadStatus{
						Thread:   domain.Thread{ID: "th-1", Active: "run-1"},
						CanSteer: true,
					}}, nil
				case host.Steer:
					close(steerEntered)
					<-ctx.Done()
					return host.Response{}, ctx.Err()
				}
				return host.Response{}, nil
			})
			var errBuf lockedBuffer
			reader4 := newChanLineReader()
			c4 := Client{API: hungAPI, Err: &errBuf, HasInput: reader4.hasInput}
			ev4, ctrl4 := c4.startBusyQueueWithOptions(t.Context(), reader4, host.Events{}, nil, busyQueueOptions{allowSteer: true})
			ev4.Started("th-1", "run-1")
			reader4.push("hung msg")
			<-steerEntered
			if rem := ctrl4.stop(); len(rem) != 0 || !strings.Contains(errBuf.String(), "steer delivery uncertain") {
				t.Fatalf("hung steer stop: rem=%v err=%q", rem, errBuf.String())
			}

			// 5. One-off bypassPermissions turn must NOT auto-steer when session is not dangerous.
			var bypassSteers int
			bypassAPI := fakeAPI(func(ctx context.Context, q host.Request, _ host.Events) (host.Response, error) {
				switch q.Op {
				case host.Status:
					return host.Response{Status: &usecase.ThreadStatus{
						Thread:   domain.Thread{ID: "th-1", Active: "run-1", Permission: policy.Bypass, Target: policy.Target{Provider: "codex"}},
						CanSteer: true,
					}}, nil
				case host.Steer:
					bypassSteers++
				}
				return host.Response{}, nil
			})
			reader5 := newChanLineReader()
			c5 := Client{API: bypassAPI, Err: io.Discard, HasInput: reader5.hasInput}
			ev5, ctrl5 := c5.startBusyQueueWithOptions(t.Context(), reader5, host.Events{}, nil, busyQueueOptions{allowSteer: true, dangerous: false})
			ev5.Started("th-1", "run-1")
			reader5.push("next turn only")
			time.Sleep(busySteerGrace + busySteerProbeGap*4)
			synctest.Wait()
			if rem := ctrl5.stop(); !slices.Equal(rem, []string{"next turn only"}) || bypassSteers != 0 {
				t.Fatalf("one-off bypass auto-steered: rem=%v steers=%d", rem, bypassSteers)
			}

			// 6. Uncertain steer disables further auto-steering for that run so item 2 stays queued.
			var uncertainCalls int
			uncertainAPI := fakeAPI(func(ctx context.Context, q host.Request, _ host.Events) (host.Response, error) {
				switch q.Op {
				case host.Status:
					return host.Response{Status: &usecase.ThreadStatus{
						Thread:   domain.Thread{ID: "th-1", Active: "run-1", Target: policy.Target{Provider: "codex"}},
						CanSteer: true,
					}}, nil
				case host.Steer:
					uncertainCalls++
					return host.Response{Steered: &host.SteerResult{Thread: "th-1", Run: "run-1", Key: q.Submit.Key, Delivery: agent.Unknown}}, nil
				}
				return host.Response{}, nil
			})
			reader6 := newChanLineReader()
			c6 := Client{API: uncertainAPI, Err: io.Discard, HasInput: reader6.hasInput}
			ev6, ctrl6 := c6.startBusyQueueWithOptions(t.Context(), reader6, host.Events{}, nil, busyQueueOptions{allowSteer: true})
			ev6.Started("th-1", "run-1")
			reader6.push("first")
			reader6.push("second")
			time.Sleep(busySteerGrace + busySteerProbeGap*5)
			synctest.Wait()
			if rem := ctrl6.stop(); !slices.Equal(rem, []string{"second"}) || uncertainCalls != 1 {
				t.Fatalf("uncertain steer did not stop auto-steer: rem=%v calls=%d", rem, uncertainCalls)
			}
		})
	})
}

func TestQueuedMessageStartingWithFilePathIsSent(t *testing.T) {
	const image = "/var/folders/t2/T/rex-clipboard-89A6.png use yellow"
	for _, tc := range []struct {
		name   string
		queued []string
		want   []string
		stderr string
	}{
		{name: "path first", queued: []string{image, "add reconnect"}, want: []string{image + "\nadd reconnect"}},
		{name: "path last", queued: []string{"add reconnect", image}, want: []string{"add reconnect\n" + image}},
		{name: "command runs alone", queued: []string{"one", "/steps", "two", "three"}, want: []string{"one", "two\nthree"}},
		{name: "unknown command keeps the rest", queued: []string{"/nope", "two"}, want: []string{"two"}, stderr: "Unknown command"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader := newChanLineReader()
			started, release := make(chan struct{}), make(chan struct{})
			sent := make(chan string, 4)
			var calls atomic.Int32
			api := fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
				if q.Op != host.Send {
					return host.Response{}, nil
				}
				if calls.Add(1) == 1 {
					close(started)
					<-release
				} else {
					sent <- q.Submit.Text
				}
				return answerFor(q, domain.Turn{Status: domain.Completed, Reply: agent.Result{Text: "ok"}}), nil
			})
			var out, errBuf bytes.Buffer
			c := Client{API: api, Out: &out, Err: &errBuf, HasInput: reader.hasInput}
			done := make(chan error, 1)
			go func() { done <- c.repl(t.Context(), launch{dir: testProject, prompt: "slow turn"}, reader) }()
			<-started
			for _, line := range tc.queued {
				reader.push(line)
			}
			for deadline := time.Now().Add(2 * time.Second); reader.hasInput() && time.Now().Before(deadline); {
				time.Sleep(5 * time.Millisecond)
			}
			close(release)
			for _, want := range tc.want {
				select {
				case got := <-sent:
					if got != want {
						t.Errorf("sent %q, want %q", got, want)
					}
				case <-time.After(2 * time.Second):
					t.Errorf("queued message %q was not sent", want)
				}
			}
			reader.push("/quit")
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(errBuf.String(), tc.stderr) || tc.stderr == "" && strings.Contains(errBuf.String(), "Unknown command") {
				t.Fatalf("stderr: %s", errBuf.String())
			}
		})
	}
}

func TestPathPromptIsNotACommand(t *testing.T) {
	for line, want := range map[string]bool{
		"/help":               true,
		"/model claude/opus":  true,
		"/plan\nnext":         true,
		"/tmp":                true,
		"/tmp/a.png":          false,
		"/tmp/a.png\nexplain": false,
		"//literal":           false,
		"text /help":          false,
		"":                    false,
	} {
		if got := isCommand(line); got != want {
			t.Errorf("isCommand(%q) = %v", line, got)
		}
	}
	if !canAutoSteerText("/tmp/a.png explain") || canAutoSteerText("/help") || canAutoSteerText("//literal") {
		t.Fatal("only messages can be steered into a running turn")
	}
}

func TestUpRecallsTheWholeQueue(t *testing.T) {
	for name, tt := range map[string]struct {
		queued []string
		keys   string
		want   []string
	}{
		"joined":            {[]string{"one", "two", "three"}, "\x1b[A!\r", []string{"one\ntwo\nthree!"}},
		"edit first line":   {[]string{"one", "two"}, "\x1b[A\x1b[A!\r", []string{"one!\ntwo"}},
		"commands":          {[]string{"one", "/compact", "two", "three"}, "\x1b[A!\r", []string{"one", "/compact", "two\nthree!"}},
		"text like command": {[]string{"see\n/tmp"}, "\x1b[A!\r", []string{"see\n/tmp!"}},
		"discard":           {[]string{"one", "two"}, "\x1b[A\x1b", nil},
		"second line":       {[]string{"one"}, "a\x1b\rb\x1b[A!\r", []string{"one", "a!\nb"}},
		"first line":        {[]string{"one", "two"}, "a\x1b\rb\x1b[A\x1b[A?\r", []string{"one\ntwo?"}},
	} {
		t.Run(name, func(t *testing.T) {
			in := strings.NewReader(tt.keys)
			reader := lineinput.New(in, io.Discard)
			c := Client{ANSI: true, Out: io.Discard, Err: io.Discard, Raw: func() (func(), error) { return func() {}, nil }, HasInput: func() bool { return in.Len() > 0 }}
			q := &busyQueue{wake: make(chan struct{}, 1), asides: newAsides()}
			ed := &lineinput.Editor{Reader: reader, Raw: c.Raw, Out: io.Discard, ANSI: true, Chrome: true}
			q.panel = c.withComposer(ed).composer()
			for _, text := range tt.queued {
				q.panel.queued = q.push(text)
			}
			for range 3 {
				q.panel.poll(c.HasInput, false, q)
			}
			if n, _ := q.waiting(); n != len(tt.want) || q.panel.queued != n {
				t.Fatal(n, q.panel.queued)
			}
			if got := q.drain(); !slices.Equal(got, tt.want) {
				t.Fatalf("%q", got)
			}
		})
	}
}
