package terminal

import (
	"bytes"
	"context"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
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
