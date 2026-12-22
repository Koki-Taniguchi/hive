package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/catalog"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/provider"
	"github.com/Koki-Taniguchi/hive/internal/terminal"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// Substitute only the endpoint discovery/accept loop. Actual stdio children,
// client parsing and rendering, journal, provider adapters, and workers run.
func TestQueueAndSteerThroughCommand(t *testing.T) {
	w := setup(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(exe, filepath.Join(w.bin, "pi")); err != nil {
		t.Fatal(err)
	}
	isolate(t, w)
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	in, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	var endpointsUnderTest endpoints
	endpointsUnderTest.serve = func(ctx context.Context, dir string, locks tx.Locker, api host.Executor) error {
		client := endpoints{connect: func(d string) (host.Executor, error) {
			if d != dir {
				return nil, os.ErrNotExist
			}
			return api, nil
		}}
		type result struct {
			code      int
			out, logs string
		}
		command := func(args ...string) result {
			var out, logs bytes.Buffer
			n := client.run(ctx, args, in, &out, &logs)
			return result{n, out.String(), logs.String()}
		}
		check := func(r result) string {
			t.Helper()
			if r.code != 0 || r.logs != "" || !json.Valid([]byte(r.out)) {
				t.Fatal(r)
			}
			return r.out
		}
		for _, provider := range []string{"codex", "pi"} {
			id := provider + "-thread"
			one := make(chan result, 1)
			go func() {
				one <- command("thread", "start", "--json", "--provider", provider, "--request-id", id, w.dir, "await-direction")
			}()
			wait := func(ready func(usecase.ThreadStatus) bool) {
				t.Helper()
				for {
					var status usecase.ThreadStatus
					raw := command("thread", "status", "--json", id)
					if raw.code == 0 && json.Unmarshal([]byte(raw.out), &status) == nil && ready(status) {
						return
					}
					select {
					case <-ctx.Done():
						t.Fatal(provider, ctx.Err(), raw)
					case <-time.After(5 * time.Millisecond):
					}
				}
			}
			wait(func(v usecase.ThreadStatus) bool { return v.CanSteer && v.Thread.Active == id })
			key := provider + "-follow"
			check(command("queue", "add", "--json", "--request-id", key, id, "old"))
			check(command("queue", "edit", "--json", id, key, "updated"))
			if got := check(command("queue", "list", "--json", id)); !strings.Contains(got, "updated") {
				t.Fatal(got)
			}
			want := agent.Accepted
			if provider == "pi" {
				want = agent.Queued
			}
			for range 2 {
				var v host.SteerResult
				raw := check(command("thread", "steer", "--json", "--steer-id", "focus", id, id, "check boundaries"))
				if err := json.Unmarshal([]byte(raw), &v); err != nil || v.Delivery != want || v.Run != id {
					t.Fatal(raw, err)
				}
			}
			var out usecase.Outcome
			if err := json.Unmarshal([]byte(check(<-one)), &out); err != nil || out.Turn.Reply.Text != "steered check boundaries" || len(out.Turn.Steers) != 1 {
				t.Fatal(out, err)
			}
			wait(func(v usecase.ThreadStatus) bool {
				return v.Thread.Active == "" && v.Waiting == 0 && v.Thread.Head == 2
			})
			var line usecase.Timeline
			if err := json.Unmarshal([]byte(check(command("thread", "show", "--json", id))), &line); err != nil || len(line.Turns) != 2 {
				t.Fatal(line, err)
			}
			if x := line.Turns[1]; x.Key != key || x.Reply.Text != "echo updated" || x.Route != policy.Handoff || x.Status != domain.Completed {
				t.Fatal(x)
			}
		}
		// Admission while the executable is exclusively held must leave
		// the prompt paused and report the failure to the server log.
		lease, ok, err := locks.(interface {
			TryUpgrade(context.Context, string) (func(), bool, error)
		}).TryUpgrade(ctx, "codex")
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
		defer lease()
		check(command("queue", "add", "--json", "codex-thread", "wait for update"))
		for {
			var status usecase.ThreadStatus
			raw := check(command("thread", "status", "--json", "codex-thread"))
			if err := json.Unmarshal([]byte(raw), &status); err != nil {
				t.Fatal(err)
			}
			if status.Paused && status.Waiting == 1 {
				break
			}
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-time.After(5 * time.Millisecond):
			}
		}
		return nil
	}
	var logs bytes.Buffer
	if n := endpointsUnderTest.run(ctx, []string{"serve"}, in, io.Discard, &logs); n != 0 || !strings.Contains(logs.String(), "codex is being upgraded") {
		t.Fatal(n, logs.String())
	}
	// Real, offline command reopens the same data after the host exits.
	if raw := invoke(t, 0, "queue", "list", "--json", "codex-thread"); !strings.Contains(raw, `"paused":true`) || !strings.Contains(raw, "wait for update") {
		t.Fatal(raw)
	}
}

func TestInteractiveBusyQueueAutoSteerThroughHost(t *testing.T) {
	w := setup(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(exe, filepath.Join(w.bin, "pi")); err != nil {
		t.Fatal(err)
	}
	isolate(t, w)
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()

	var endpointsUnderTest endpoints
	endpointsUnderTest.serve = func(ctx context.Context, _ string, _ tx.Locker, api host.Executor) error {
		for _, name := range []string{"codex", "pi"} {
			t.Run(name, func(t *testing.T) {
				pr, pw, err := os.Pipe()
				if err != nil {
					t.Fatal(err)
				}
				defer pr.Close()
				defer pw.Close()

				var out, logs safeBuffer
				hasInput := make(chan struct{}, 1)
				client := terminal.Client{
					Projects:     localProjects{},
					API:          api,
					In:           pr,
					Out:          &out,
					Err:          &logs,
					Interactive:  true,
					Capabilities: provider.Capabilities,
					HasInput: func() bool {
						select {
						case <-hasInput:
							return true
						default:
							return false
						}
					},
				}
				done := make(chan int, 1)
				go func() {
					done <- client.Run(ctx, []string{"-C", w.dir, "--provider", name, "--no-orch", "--no-memory", "await-direction"})
				}()

				// Wait for the turn to be running and steerable, then enter a message mid-turn.
				var tid string
				for {
					res, err := api.Call(ctx, host.Request{Op: host.List, Query: catalog.Query{Project: w.dir}}, host.Events{})
					if err == nil && len(res.Threads) > 0 {
						for _, th := range res.Threads {
							if th.Active != "" && th.Target.Provider == name {
								st, err := api.Call(ctx, host.Request{Op: host.Status, Thread: th.ID}, host.Events{})
								if err == nil && st.Status != nil && st.Status.CanSteer {
									tid = th.ID
									break
								}
							}
						}
					}
					if tid != "" {
						break
					}
					select {
					case <-ctx.Done():
						t.Fatalf("timed out waiting for steerable %s turn; out=%s logs=%s", name, out.String(), logs.String())
					case <-time.After(10 * time.Millisecond):
					}
				}

				if _, err := io.WriteString(pw, "steer from queue\n"); err != nil {
					t.Fatal(err)
				}
				hasInput <- struct{}{}

				// Wait until the active turn completes via auto-steer, then quit REPL.
				for {
					st, err := api.Call(ctx, host.Request{Op: host.Status, Thread: tid}, host.Events{})
					if err == nil && st.Status != nil && st.Status.Thread.Active == "" && st.Status.Thread.Head >= 1 {
						break
					}
					select {
					case <-ctx.Done():
						t.Fatalf("timed out waiting for auto-steered %s turn to finish; out=%s logs=%s", name, out.String(), logs.String())
					case <-time.After(20 * time.Millisecond):
					}
				}

				_, _ = io.WriteString(pw, "/quit\n")
				if code := <-done; code != 0 {
					t.Fatalf("client exited %d; out=%s logs=%s", code, out.String(), logs.String())
				}

				show, err := api.Call(ctx, host.Request{Op: host.Show, Thread: tid}, host.Events{})
				if err != nil || show.Timeline == nil {
					t.Fatalf("show failed: %v", err)
				}
				if len(show.Timeline.Turns) != 1 {
					t.Fatalf("expected 1 turn (auto-steered, no duplicate second turn), got %d turns", len(show.Timeline.Turns))
				}
				turn := show.Timeline.Turns[0]
				if turn.Reply.Text != "steered steer from queue" || len(turn.Steers) != 1 || turn.Steers[0].Text != "steer from queue" {
					t.Fatalf("unexpected turn result: reply=%q steers=%+v", turn.Reply.Text, turn.Steers)
				}
			})
		}
		return nil
	}
	in, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	var logs bytes.Buffer
	if n := endpointsUnderTest.run(ctx, []string{"serve"}, in, io.Discard, &logs); n != 0 {
		t.Fatalf("serve exited %d: %s", n, logs.String())
	}
}

type safeBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
