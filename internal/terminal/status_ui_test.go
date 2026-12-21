package terminal

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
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

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestWindowTitleSanitizesAndRespectsANSI(t *testing.T) {
	var b bytes.Buffer
	setWindowTitle(&b, false, "実行中", "t1")
	if b.Len() != 0 {
		t.Fatalf("unexpected output without ANSI: %q", b.String())
	}
	setWindowTitle(&b, true, "running", "t1\x07\x1b[31m")
	got := b.String()
	if !strings.HasPrefix(got, "\033]0;hive · running · t1") || !strings.HasSuffix(got, "\007") {
		t.Fatalf("unexpected title: %q", got)
	}
	if strings.Count(got, "\x07") != 1 || strings.Count(got, "\x1b") != 1 {
		t.Fatalf("control sequence leaked into OSC title: %q", got)
	}
}

func TestSpinnerLifecycleAndNilSafety(t *testing.T) {
	var nilSpin *spinner
	nilSpin.pause()
	nilSpin.resume("x")
	nilSpin.setDetail("tool")
	nilSpin.addOutputBytes(20)
	nilSpin.stop()

	var disabled bytes.Buffer
	if s := startSpinner(&disabled, style{on: true}, false, "wait", time.Millisecond); s != nil || disabled.Len() != 0 {
		t.Fatal("disabled spinner should return nil")
	}

	synctest.Test(t, func(t *testing.T) {
		var buf lockedBuffer
		s := startSpinner(&buf, style{on: true}, true, "", 50*time.Millisecond)
		s.addOutputBytes(40)
		s.setDetail("WebSearch")
		time.Sleep(120 * time.Millisecond)
		synctest.Wait()
		s.pause()
		s.resume("処理中")
		time.Sleep(60 * time.Millisecond)
		synctest.Wait()
		s.stop()
		s.stop() // idempotent

		out := buf.String()
		for _, want := range []string{"·", "✢", "↓ 10 tokens", "WebSearch", "処", "理", "ctrl+c to cancel", "\r\033[2K"} {
			if !strings.Contains(out, want) {
				t.Errorf("spinner output missing %q in %q", want, out)
			}
		}
	})

	// Plain (non-ANSI) shimmer passthrough & empty string.
	plain := &spinner{st: style{on: false}}
	if plain.shimmer("Thinking") != "Thinking" {
		t.Fatalf("plain shimmer = %q", plain.shimmer("Thinking"))
	}
	ansi := &spinner{st: style{on: true}}
	if ansi.shimmer("") != "" {
		t.Fatalf("empty shimmer = %q", ansi.shimmer(""))
	}

	// Narrow terminal keeps spinner line strictly within width-1 and preserves valid UTF-8 when trimming long thoughts.
	var narrow lockedBuffer
	sp := startSpinnerWithWidth(&narrow, style{on: true}, true, "Thinking", time.Hour, func() int { return 60 })
	sp.addThought(strings.Repeat("日本語の推論テキストを確認しています。", 60))
	sp.stop()
	outStr := narrow.String()
	if strings.Contains(outStr, "\ufffd") {
		t.Fatalf("UTF-8 corruption in thought buffer trim: %q", outStr)
	}
	for seg := range strings.SplitSeq(outStr, "\r\033[2K") {
		if w := lineinput.VisibleWidth(seg); w > 59 {
			t.Fatalf("spinner line exceeded width-1 (59): %d (%q)", w, seg)
		}
	}
}

func TestCallUpdatesSpinnerAndWindowTitle(t *testing.T) {
	var out, errOut lockedBuffer
	api := fakeAPI(func(ctx context.Context, q host.Request, ev host.Events) (host.Response, error) {
		if ev.Started != nil {
			ev.Started("t1", "k1")
		}
		if ev.Confirm != nil {
			ev.Confirm(ctx, agent.Approval{Run: "k1", Action: "cmd"})
		}
		if ev.Input != nil {
			ev.Input(ctx, agent.Question{Run: "k1", Origin: "claude", Header: "H", Text: "Q"})
		}
		if ev.Text != nil {
			ev.Text("hello")
		}
		return host.Response{Outcome: &usecase.Outcome{
			Turn: domain.Turn{
				Key:    "k1",
				Status: domain.Completed,
				Route:  policy.Fresh,
				At:     policy.Anchor{Thread: "t1", Target: policy.Target{Provider: "codex"}},
				Reply:  agent.Result{Text: "hello"},
			},
		}}, nil
	})
	c := Client{API: api, ANSI: true, Out: &out, Err: &errOut}
	interactive := &host.Events{
		Confirm: func(context.Context, agent.Approval) agent.Decision { return agent.Decision{Allow: true} },
		Input:   func(context.Context, agent.Question) []string { return []string{"ok"} },
	}
	req := host.Request{Op: host.Send, Submit: usecase.Submit{Thread: "t1", Key: "k1", Text: "hi"}}
	if _, err := c.call(context.Background(), req, false, interactive); err != nil {
		t.Fatal(err)
	}
	gotErr := errOut.String()
	for _, want := range []string{
		"\033]0;hive · running · t1\007",
		"\033]0;hive · approval · t1\007",
		"\033]0;hive · input · t1\007",
		"\033]0;hive · idle · t1\007",
		"ctrl+c to cancel",
	} {
		if !strings.Contains(gotErr, want) {
			t.Errorf("stderr missing %q in %q", want, gotErr)
		}
	}

	errOut.buf.Reset()
	failClient := Client{
		API: fakeAPI(func(context.Context, host.Request, host.Events) (host.Response, error) {
			return host.Response{}, errors.New("boom")
		}),
		ANSI: true, Out: &out, Err: &errOut,
	}
	if _, err := failClient.call(context.Background(), req, false, nil); err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(errOut.String(), "\033]0;hive · error · t1\007") {
		t.Fatalf("expected error title, got %q", errOut.String())
	}
}
