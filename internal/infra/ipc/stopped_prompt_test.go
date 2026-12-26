package ipc

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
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

func interrupted() host.Response {
	return host.Response{Outcome: &usecase.Outcome{Turn: domain.Turn{Status: domain.Interrupted}}}
}

func TestStopDuringPromptKeepsTheConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &Server{token: secret(), api: stubExecutor(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
			h.Started("k", "k")
			run, stop := context.WithCancel(ctx)
			time.AfterFunc(time.Minute, stop)
			if h.Confirm(run, agent.Approval{Run: "k", Action: "first"}).Allow {
				t.Error("approved after stop")
			}
			time.Sleep(time.Minute) // the late answer to the first prompt arrives
			if h.Confirm(ctx, agent.Approval{Run: "k", Action: "second"}).Allow {
				t.Error("late answer used for a later prompt")
			}
			return interrupted(), nil
		})}
		a, b := net.Pipe()
		var wg sync.WaitGroup
		defer wg.Wait()
		defer a.Close()
		wg.Go(func() { s.handle(t.Context(), b) })
		enc, in := json.NewEncoder(a), bufio.NewScanner(a)
		if err := enc.Encode(command{Version: version, Token: s.token, Request: start("k")}); err != nil {
			t.Fatal(err)
		}
		read := func() (m frame) {
			t.Helper()
			if !in.Scan() || json.Unmarshal(in.Bytes(), &m) != nil {
				t.Fatal("connection closed without a result", in.Err())
			}
			return m
		}
		read()
		ask := read()
		time.Sleep(90 * time.Second)
		wg.Go(func() { enc.Encode(answer{Nonce: ask.Nonce, Allow: true}) })
		if m := read(); m.Result == nil || m.Result.Outcome.Turn.Status != domain.Interrupted {
			t.Fatalf("got %+v, want the interrupted result", m)
		}
	})
}

func TestStopByAnotherClientClosesThePrompt(t *testing.T) {
	for _, kind := range []string{"approval", "question"} {
		t.Run(kind, func(t *testing.T) {
			ctx, r := setup(t, func(run context.Context, q agent.Request, h agent.Hooks) (agent.Result, error) {
				if kind == "approval" && h.Ask(q.Key, "action", "x") || kind == "question" && h.Answer(askSample(q.Key)) != nil {
					t.Error("answered after stop")
				}
				return agent.Result{}, run.Err()
			})
			wait := func(prompt context.Context) {
				if _, err := r.Call(ctx, host.Request{Op: host.Stop, Thread: "k", Key: "k"}, host.Events{}); err != nil {
					t.Error(err)
				}
				select {
				case <-prompt.Done():
				case <-time.After(2 * time.Second):
					t.Error("the prompt stayed open")
				}
			}
			v, err := r.Call(ctx, start("k"), host.Events{
				Confirm: func(prompt context.Context, _ agent.Approval) agent.Decision {
					wait(prompt)
					return agent.Decision{Allow: true}
				},
				Input: func(prompt context.Context, _ agent.Question) []string {
					wait(prompt)
					return []string{"exact"}
				},
			})
			if err != nil || v.Outcome == nil || v.Outcome.Turn.Status != domain.Interrupted {
				t.Fatal(v, err)
			}
		})
	}
}

// scripted is a server that sends an approval and then follows the script.
func scripted(t *testing.T, script func(enc *json.Encoder, in *bufio.Scanner)) Remote {
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	return Remote{token: secret(), dial: func(context.Context) (net.Conn, error) {
		a, b := net.Pipe()
		wg.Go(func() {
			defer b.Close()
			enc, in := json.NewEncoder(b), bufio.NewScanner(b)
			in.Scan()
			enc.Encode(frame{Started: &domain.Effect{Thread: "k", Key: "k"}})
			enc.Encode(frame{Ask: &agent.Approval{Run: "k", Action: "bash"}, Nonce: "n"})
			script(enc, in)
		})
		return a, nil
	}}
}

func TestClosedServerCancelsThePrompt(t *testing.T) {
	r := scripted(t, func(*json.Encoder, *bufio.Scanner) {})
	_, err := r.Call(t.Context(), start("k"), host.Events{Confirm: func(prompt context.Context, _ agent.Approval) agent.Decision {
		select {
		case <-prompt.Done():
		case <-time.After(2 * time.Second):
			t.Error("the prompt stayed open")
		}
		return agent.Decision{}
	}})
	if err == nil || !strings.Contains(err.Error(), "server connection lost") {
		t.Fatal(err)
	}
}

func TestFramesAroundAPromptArriveOnce(t *testing.T) {
	// The first frame after the prompt cancels it, and all of them count.
	r := scripted(t, func(enc *json.Encoder, _ *bufio.Scanner) {
		for _, text := range []string{"a", "b", "c"} {
			enc.Encode(frame{Text: text})
		}
		res := interrupted()
		enc.Encode(frame{Result: &res})
	})
	var text strings.Builder
	v, err := r.Call(t.Context(), start("k"), host.Events{
		Text: func(s string) { text.WriteString(s) },
		Confirm: func(prompt context.Context, _ agent.Approval) agent.Decision {
			select {
			case <-prompt.Done():
			case <-time.After(2 * time.Second):
				t.Error("the prompt stayed open")
			}
			return agent.Decision{Allow: true}
		},
	})
	if err != nil || v.Outcome == nil || text.String() != "abc" {
		t.Fatal(v, err, text.String())
	}
}

func TestResultSurvivesAnAnswerThatCannotBeSent(t *testing.T) {
	answered := make(chan struct{})
	r := scripted(t, func(enc *json.Encoder, _ *bufio.Scanner) {
		<-answered
		// Let the client start to send its answer, which nobody reads.
		time.Sleep(50 * time.Millisecond)
		res := interrupted()
		enc.Encode(frame{Result: &res})
	})
	v, err := r.Call(t.Context(), start("k"), host.Events{Confirm: func(context.Context, agent.Approval) agent.Decision {
		close(answered)
		return agent.Decision{Allow: true}
	}})
	if err != nil || v.Outcome == nil || v.Outcome.Turn.Status != domain.Interrupted {
		t.Fatal(v, err)
	}
}

func TestOversizedRequest(t *testing.T) {
	s := &Server{token: secret(), api: stubExecutor(func(context.Context, host.Request, host.Events) (host.Response, error) {
		return host.Response{Output: "ok"}, nil
	})}
	var wg sync.WaitGroup
	defer wg.Wait()
	dial := func() net.Conn {
		a, b := net.Pipe()
		wg.Go(func() { s.handle(t.Context(), b) })
		return a
	}
	sized := func(size int) host.Request {
		q := start("big")
		data, err := json.Marshal(command{Version: version, Token: s.token, Request: q})
		if err != nil {
			t.Fatal(err)
		}
		q.Submit.Text += strings.Repeat("x", size-len(data)-1) // and the line feed
		return q
	}
	r := Remote{token: s.token, dial: func(context.Context) (net.Conn, error) { return dial(), nil }}
	if v, err := r.Call(t.Context(), sized(maxRequest), host.Events{}); err != nil || v.Output != "ok" {
		t.Fatal("a request of the maximum size must pass", err)
	}
	if _, err := r.Call(t.Context(), sized(maxRequest+1), host.Events{}); err == nil || !strings.Contains(err.Error(), "request too large") {
		t.Fatal("client:", err)
	}
	// An older client sends the whole request before it reads the answer.
	c := dial()
	defer c.Close()
	c.SetDeadline(time.Now().Add(2 * time.Second))
	if err := json.NewEncoder(c).Encode(command{Version: version, Token: s.token, Request: sized(3 * maxRequest)}); err != nil {
		t.Fatal("server stopped reading:", err)
	}
	var m frame
	if err := json.NewDecoder(c).Decode(&m); err != nil || !strings.Contains(m.Error, "request too large") {
		t.Fatal("server:", m.Error, err)
	}
}
