package terminal

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
)

func TestApprovalOverlayAllowDenyAndFeedback(t *testing.T) {
	var errOut bytes.Buffer
	c := Client{
		ANSI: true,
		Err:  &errOut,
		Raw:  func() (func(), error) { return func() {}, nil },
	}
	a := agent.Approval{Run: "r1", Action: "bash", Details: "ls -la", Feedback: true}

	// 1) Hotkey 'y' allows immediately.
	dec := c.review(context.Background(), lineinput.New(strings.NewReader("y"), &errOut), a)
	if !dec.Allow || !strings.Contains(errOut.String(), "✓ Allowed") {
		t.Fatalf("allow got %+v, err=%q", dec, errOut.String())
	}

	// 2) Down arrow + Enter denies.
	errOut.Reset()
	dec = c.review(context.Background(), lineinput.New(strings.NewReader("\x1b[B\r"), &errOut), a)
	if dec.Allow || dec.Message != "" || !strings.Contains(errOut.String(), "✗ Denied") {
		t.Fatalf("deny got %+v, err=%q", dec, errOut.String())
	}

	// 3) Up arrow (wraps to feedback) + Enter + reason line sends feedback.
	errOut.Reset()
	dec = c.review(context.Background(), lineinput.New(strings.NewReader("\x1b[A\rshow diff only\n"), &errOut), a)
	if dec.Allow || dec.Message != "show diff only" {
		t.Fatalf("feedback got %+v", dec)
	}

	// 4) Feedback chosen with empty reason falls back to plain deny.
	errOut.Reset()
	dec = c.review(context.Background(), lineinput.New(strings.NewReader("r\n"), &errOut), a)
	if dec.Allow || dec.Message != "" {
		t.Fatalf("empty feedback got %+v", dec)
	}

	// 5) Escape or EOF denies cleanly.
	for _, seq := range []string{"\x1b", ""} {
		dec = c.review(context.Background(), lineinput.New(strings.NewReader(seq), &errOut), a)
		if dec.Allow || dec.Message != "" {
			t.Fatalf("seq %q got %+v", seq, dec)
		}
	}

	// 6) Raw mode error falls back to cooked "yes" prompt.
	errOut.Reset()
	c.Raw = func() (func(), error) { return nil, errors.New("no tty") }
	dec = c.review(context.Background(), lineinput.New(strings.NewReader("yes\n"), &errOut), a)
	if !dec.Allow {
		t.Fatalf("cooked fallback failed: %+v", dec)
	}
}

func TestQuestionOverlaySelectionFreeformAndConfirm(t *testing.T) {
	var errOut bytes.Buffer
	c := Client{
		ANSI: true,
		Err:  &errOut,
		Raw:  func() (func(), error) { return func() {}, nil },
	}
	q := agent.Question{
		Run:         "r1",
		Origin:      "codex",
		Header:      "方式選択",
		Text:        "どちらにしますか？",
		Freeform:    true,
		ConfirmSend: true,
		Options: []agent.Option{
			{Label: "A案", Description: "シンプル"},
			{Label: "B案", Description: "高速"},
		},
	}

	// 1) Hotkey '2' selects B案, then 'y' confirms Codex send.
	ans := c.ask(context.Background(), lineinput.New(strings.NewReader("2y"), &errOut), q)
	if !slices.Equal(ans, []string{"B案"}) {
		t.Fatalf("got %v", ans)
	}

	// 2) Hotkey '1' then 'n' cancels confirmation.
	ans = c.ask(context.Background(), lineinput.New(strings.NewReader("1n"), &errOut), q)
	if len(ans) != 0 {
		t.Fatalf("expected cancel, got %v", ans)
	}

	// 3) Freeform option (Down x2 + Enter + text + 'y').
	qNoConfirm := q
	qNoConfirm.ConfirmSend = false
	ans = c.ask(context.Background(), lineinput.New(strings.NewReader("\x1b[B\x1b[B\rcustom idea\n"), &errOut), qNoConfirm)
	if !slices.Equal(ans, []string{"custom idea"}) {
		t.Fatalf("freeform got %v", ans)
	}

	// 4) Freeform with empty input declines; explicit decline option declines.
	ans = c.ask(context.Background(), lineinput.New(strings.NewReader("\x1b[B\x1b[B\r\n"), &errOut), qNoConfirm)
	if len(ans) != 0 {
		t.Fatalf("empty freeform got %v", ans)
	}
	ans = c.ask(context.Background(), lineinput.New(strings.NewReader("\x1b[A\r"), &errOut), qNoConfirm)
	if len(ans) != 0 {
		t.Fatalf("decline got %v", ans)
	}

	// 5) Multi-select falls back to cooked prompt (1,2).
	qMulti := qNoConfirm
	qMulti.Multiple = true
	ans = c.ask(context.Background(), lineinput.New(strings.NewReader("1,2\n"), &errOut), qMulti)
	if !slices.Equal(ans, []string{"A案", "B案"}) {
		t.Fatalf("multi fallback got %v", ans)
	}

	// 6) Narrow terminal truncates every overlay row strictly below terminal width so redraws never wrap.
	errOut.Reset()
	cNarrow := Client{
		ANSI:  true,
		Err:   &errOut,
		Raw:   func() (func(), error) { return func() {}, nil },
		Width: func() int { return 36 },
	}
	idx, ok := cNarrow.chooseOverlay(context.Background(), &errOut, lineinput.New(strings.NewReader("\x1b[B\r"), &errOut), "Very long approval title", []overlayChoice{
		{label: "[a] Always allow (session)", desc: "Auto-allow this tool for the rest of this session"},
		{label: "[n] Deny", desc: "Decline and return immediately"},
	})
	if !ok || idx != 1 {
		t.Fatalf("narrow overlay got (%d, %v)", idx, ok)
	}
	for row := range strings.SplitSeq(errOut.String(), "\r\n") {
		if i := strings.LastIndex(row, "\033[J"); i >= 0 {
			row = row[i+3:]
		}
		if w := lineinput.VisibleWidth(row); w > 35 {
			t.Fatalf("overlay row exceeded width-1 (35): %d (%q)", w, row)
		}
	}
}
