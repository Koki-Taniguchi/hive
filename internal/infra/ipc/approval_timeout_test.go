package ipc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

type stubExecutor func(context.Context, host.Request, host.Events) (host.Response, error)

func (f stubExecutor) Call(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
	return f(ctx, q, h)
}

func TestApprovalPromptWaitsPastOldTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var got agent.Decision
		s := &Server{
			token: secret(),
			api: stubExecutor(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
				h.Started(q.Submit.Key, q.Submit.Key)
				got = h.Confirm(ctx, agent.Approval{Run: q.Submit.Key, Action: "bash", Details: "echo hi"})
				return host.Response{Outcome: &usecase.Outcome{Turn: domain.Turn{
					Status: domain.Completed,
					Reply:  agent.Result{Text: "done"},
				}}}, nil
			}),
		}
		var wg sync.WaitGroup
		r := Remote{
			token: s.token,
			dial: func(context.Context) (net.Conn, error) {
				a, b := net.Pipe()
				wg.Go(func() { s.handle(t.Context(), b) })
				return a, nil
			},
		}
		res, err := r.Call(t.Context(), start("k1"), host.Events{
			Confirm: func(ctx context.Context, a agent.Approval) agent.Decision {
				time.Sleep(30 * time.Minute)
				return agent.Decision{Allow: true}
			},
		})
		wg.Wait()
		if err != nil {
			t.Fatalf("Call returned error: %v", err)
		}
		if !got.Allow {
			t.Fatalf("server saw Allow=false, want Allow=true")
		}
		if res.Outcome == nil || res.Outcome.Turn.Reply.Text != "done" {
			t.Fatalf("unexpected result: %+v", res)
		}
	})
}

func TestQuestionPromptWaitsPastOldTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var got []string
		s := &Server{
			token: secret(),
			api: stubExecutor(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
				h.Started(q.Submit.Key, q.Submit.Key)
				got = h.Input(ctx, agent.Question{
					Run:     q.Submit.Key,
					Origin:  "codex",
					Header:  "Choice",
					Text:    "Pick one",
					Options: []agent.Option{{Label: "yes"}},
				})
				return host.Response{Outcome: &usecase.Outcome{Turn: domain.Turn{
					Status: domain.Completed,
					Reply:  agent.Result{Text: "answered"},
				}}}, nil
			}),
		}
		var wg sync.WaitGroup
		r := Remote{
			token: s.token,
			dial: func(context.Context) (net.Conn, error) {
				a, b := net.Pipe()
				wg.Go(func() { s.handle(t.Context(), b) })
				return a, nil
			},
		}
		res, err := r.Call(t.Context(), start("k2"), host.Events{
			Input: func(ctx context.Context, q agent.Question) []string {
				time.Sleep(30 * time.Minute)
				return []string{"yes"}
			},
		})
		wg.Wait()
		if err != nil {
			t.Fatalf("Call returned error: %v", err)
		}
		if !slices.Equal(got, []string{"yes"}) {
			t.Fatalf("server saw %v, want [yes]", got)
		}
		if res.Outcome == nil || res.Outcome.Turn.Reply.Text != "answered" {
			t.Fatalf("unexpected result: %+v", res)
		}
	})
}

func TestDisconnectDuringPendingApprovalDenies(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var got agent.Decision
		var runErr error
		s := &Server{
			token: secret(),
			api: stubExecutor(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
				h.Started(q.Submit.Key, q.Submit.Key)
				got = h.Confirm(ctx, agent.Approval{Run: q.Submit.Key, Action: "bash", Details: "rm"})
				runErr = ctx.Err()
				return host.Response{Outcome: &usecase.Outcome{Turn: domain.Turn{Status: domain.Completed}}}, nil
			}),
		}
		a, b := net.Pipe()
		var wg sync.WaitGroup
		wg.Go(func() { s.handle(t.Context(), b) })

		enc := json.NewEncoder(a)
		if err := enc.Encode(command{Version: version, Token: s.token, Request: start("k3")}); err != nil {
			t.Fatal(err)
		}
		in := bufio.NewScanner(a)
		// Read Started and Ask frames, then drop the client connection.
		if !in.Scan() || !in.Scan() {
			t.Fatalf("expected started and ask frames, err=%v", in.Err())
		}
		_ = a.Close()
		wg.Wait()
		if got.Allow || runErr != nil {
			t.Fatalf("got=%+v runErr=%v, want denied with live run context", got, runErr)
		}
	})
}

func TestFailedReplyWriteWrapsConnectionLost(t *testing.T) {
	t.Run("connection lost", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			inConfirm := make(chan struct{})
			closed := make(chan struct{})
			var wg sync.WaitGroup
			r := Remote{
				token: secret(),
				dial: func(context.Context) (net.Conn, error) {
					a, b := net.Pipe()
					wg.Go(func() {
						defer b.Close()
						in := bufio.NewScanner(b)
						if !in.Scan() {
							return
						}
						enc := json.NewEncoder(b)
						_ = enc.Encode(frame{Started: &domain.Effect{Thread: "k4", Key: "k4"}})
						_ = enc.Encode(frame{Ask: &agent.Approval{Run: "k4", Action: "bash"}, Nonce: "n1"})
						<-inConfirm
						_ = b.Close()
						close(closed)
					})
					return a, nil
				},
			}
			_, err := r.Call(t.Context(), start("k4"), host.Events{
				Confirm: func(ctx context.Context, a agent.Approval) agent.Decision {
					close(inConfirm)
					<-closed
					return agent.Decision{Allow: true}
				},
			})
			wg.Wait()
			if !errors.Is(err, host.ErrLost) || !strings.Contains(err.Error(), "server connection lost, inspect thread before retrying") {
				t.Fatalf("err = %v, want wrapped connection lost error", err)
			}
		})
	})

	t.Run("context canceled", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			var wg sync.WaitGroup
			r := Remote{
				token: secret(),
				dial: func(context.Context) (net.Conn, error) {
					a, b := net.Pipe()
					wg.Go(func() {
						defer b.Close()
						in := bufio.NewScanner(b)
						if !in.Scan() {
							return
						}
						enc := json.NewEncoder(b)
						_ = enc.Encode(frame{Started: &domain.Effect{Thread: "k5", Key: "k5"}})
						_ = enc.Encode(frame{Ask: &agent.Approval{Run: "k5", Action: "bash"}, Nonce: "n2"})
						<-ctx.Done()
					})
					return a, nil
				},
			}
			_, err := r.Call(ctx, start("k5"), host.Events{
				Confirm: func(ctx context.Context, a agent.Approval) agent.Decision {
					cancel()
					synctest.Wait()
					return agent.Decision{Allow: true}
				},
			})
			wg.Wait()
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("err = %v, want context.Canceled", err)
			}
		})
	})
}
