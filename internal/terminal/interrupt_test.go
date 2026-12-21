package terminal

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

type blockingReader struct {
	lines chan string
	waits chan struct{}
}

func (b *blockingReader) ReadLine(ctx context.Context) (string, error) {
	if b.waits != nil {
		select {
		case b.waits <- struct{}{}:
		default:
		}
	}
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case line, ok := <-b.lines:
		if !ok {
			return "", io.EOF
		}
		return line, nil
	}
}

func TestCtrlCStopsRunningLLMThenExitsWhenIdle(t *testing.T) {
	interrupts := make(chan struct{}, 2)
	started := make(chan struct{})
	stopped := make(chan struct{}, 1)

	var mu sync.Mutex
	var stopCalls []host.Request
	var replStates []bool

	api := fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
		switch q.Op {
		case host.Send:
			if h.Started != nil {
				h.Started(q.Submit.ThreadID(), q.Submit.Key)
			}
			select {
			case <-started:
			default:
				close(started)
			}
			select {
			case <-stopped:
				return host.Response{Outcome: &usecase.Outcome{Turn: domain.Turn{
					Key:    q.Submit.Key,
					At:     policy.Anchor{Thread: q.Submit.ThreadID()},
					Status: domain.Interrupted,
				}}}, nil
			case <-ctx.Done():
				return host.Response{}, ctx.Err()
			}
		case host.Stop:
			mu.Lock()
			stopCalls = append(stopCalls, q)
			mu.Unlock()
			select {
			case stopped <- struct{}{}:
			default:
			}
			return host.Response{}, nil
		default:
			return host.Response{}, nil
		}
	})

	in := &blockingReader{lines: make(chan string, 2), waits: make(chan struct{}, 4)}
	in.lines <- "long running task"

	var out, errBuf bytes.Buffer
	client := Client{
		API:        api,
		Out:        &out,
		Err:        &errBuf,
		Interrupts: interrupts,
		OnREPL:     func(on bool) { replStates = append(replStates, on) },
	}

	done := make(chan error, 1)
	go func() {
		done <- client.repl(context.Background(), launch{dir: testProject, provider: "codex"}, in)
	}()

	// Wait for 1st prompt read, then wait for LLM turn to start.
	<-in.waits
	<-started

	// 1st Ctrl+C stops the running LLM turn and stays in REPL.
	interrupts <- struct{}{}

	// Wait until REPL loops back to the 2nd idle prompt read!
	<-in.waits

	// 2nd Ctrl+C while LLM is stopped exits the CLI cleanly.
	interrupts <- struct{}{}
	if err := <-done; err != nil {
		t.Fatalf("expected clean exit on idle Ctrl+C, got %v", err)
	}
	mu.Lock()
	if len(stopCalls) != 1 || stopCalls[0].Op != host.Stop {
		t.Fatalf("expected 1 host.Stop call, got %+v", stopCalls)
	}
	mu.Unlock()
	if len(replStates) != 2 || !replStates[0] || replStates[1] {
		t.Fatalf("unexpected OnREPL transitions: %v", replStates)
	}
	if !strings.Contains(errBuf.String(), "Stopping") {
		t.Fatalf("expected Stopping notice, got %q", errBuf.String())
	}
	if !strings.Contains(out.String(), "Resume this session with:\nhive --resume ") {
		t.Fatalf("expected resume hint on exit, got %q", out.String())
	}
}

func TestRawModeCtrlCStopsBackgroundRunThenExits(t *testing.T) {
	var stops int
	var threadID, runKey string
	api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		switch q.Op {
		case host.Send:
			threadID, runKey = q.Submit.ThreadID(), q.Submit.Key
			return host.Response{Accepted: &domain.Effect{Thread: threadID, Key: runKey}}, nil
		case host.Status:
			active := runKey
			if stops > 0 {
				active = ""
			}
			return host.Response{Status: &usecase.ThreadStatus{Thread: domain.Thread{ID: threadID, Active: active}}}, nil
		case host.Stop:
			stops++
			return host.Response{}, nil
		default:
			return host.Response{}, nil
		}
	})

	// Submit "/bg work\r", then 1st Ctrl+C stops background run, 2nd Ctrl+C exits CLI cleanly.
	var out, errBuf bytes.Buffer
	reader := lineinput.New(strings.NewReader("/bg work\r\x03\x03"), &errBuf)
	client := Client{
		API:   api,
		Out:   &out,
		Err:   &errBuf,
		Raw:   func() (func(), error) { return func() {}, nil },
		Width: func() int { return 80 },
	}
	if err := client.repl(context.Background(), launch{dir: testProject, provider: "codex"}, reader); err != nil {
		t.Fatalf("raw REPL failed: %v", err)
	}
	if stops != 1 {
		t.Fatalf("expected 1 background stop before exit, got %d", stops)
	}
	if !strings.Contains(errBuf.String(), "Stopped active run") {
		t.Fatalf("expected Stopped active run notice, got %q", errBuf.String())
	}
}

func TestCtrlCStopsFollowAndStaleSendFallback(t *testing.T) {
	interrupts := make(chan struct{}, 2)
	followStarted := make(chan struct{})
	sendStarted := make(chan struct{})
	api := fakeAPI(func(ctx context.Context, q host.Request, _ host.Events) (host.Response, error) {
		switch q.Op {
		case host.Follow:
			close(followStarted)
			<-ctx.Done()
			return host.Response{}, ctx.Err()
		case host.Send:
			close(sendStarted)
			<-ctx.Done()
			return host.Response{}, ctx.Err()
		case host.Stop:
			return host.Response{}, domain.ErrStale
		default:
			return host.Response{}, nil
		}
	})
	var out, errBuf bytes.Buffer
	client := Client{API: api, Out: &out, Err: &errBuf, Interrupts: interrupts}

	// Follow detaches immediately on Ctrl+C -> returns errTurnInterrupted.
	go func() {
		<-followStarted
		interrupts <- struct{}{}
	}()
	_, err := client.call(context.Background(), host.Request{Op: host.Follow, Thread: "t1", Key: "k1"}, false, nil)
	if !errors.Is(err, errTurnInterrupted) {
		t.Fatalf("expected errTurnInterrupted from Follow, got %v", err)
	}

	// Send where Stop returns ErrStale cancels callCtx immediately -> returns errTurnInterrupted.
	go func() {
		<-sendStarted
		interrupts <- struct{}{}
	}()
	_, err = client.call(context.Background(), host.Request{Op: host.Send, Submit: usecase.Submit{Key: "k2", Text: "hi"}}, false, nil)
	if !errors.Is(err, errTurnInterrupted) {
		t.Fatalf("expected errTurnInterrupted when Stop returns ErrStale, got %v", err)
	}
}
