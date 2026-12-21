package terminal

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/models"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

func TestInteractiveThreadPickerFilterAndScroll(t *testing.T) {
	now := time.Unix(10_000, 0).Local()
	rows := make([]domain.Thread, 12)
	for i := range rows {
		rows[i] = domain.Thread{
			ID:      fmt.Sprintf("th-%02d", i+1),
			Title:   fmt.Sprintf("task %02d", i+1),
			Project: "/repo",
			Target:  policy.Target{Provider: "codex"},
			Updated: now,
		}
	}
	rows[11].Title = "auth fix"
	rows[11].Target.Provider = "claude"

	// Move up (wraps to last, scrolling offset), move down, filter "auth", backspace, Ctrl+U,
	// filter "zzz" + Enter (ignored on 0 matches), Ctrl+U, filter "claude auth" + Enter.
	seq := "\x1b[A\x1b[B" + "auth" + "\x7f" + "\x15" + "zzz\r" + "\x15" + "claude auth\r"
	var out, errOut bytes.Buffer
	c := Client{
		ANSI:  true,
		Out:   &out,
		Err:   &errOut,
		Raw:   func() (func(), error) { return func() {}, nil },
		Width: func() int { return 36 },
	}
	in := lineinput.New(strings.NewReader(seq), &errOut)
	got, err := c.pickThread(context.Background(), rows, in)
	if err != nil || got.ID != "th-12" {
		t.Fatalf("got (%+v, %v)", got, err)
	}
	if !strings.Contains(out.String(), "No matching items") || !strings.Contains(out.String(), "…") {
		t.Fatalf("expected empty-match notice and truncation in %q", out.String())
	}

	// Cancel with Escape returns empty thread, nil error.
	out.Reset()
	in2 := lineinput.New(strings.NewReader("\x1b"), &errOut)
	got, err = c.pickThread(context.Background(), rows, in2)
	if err != nil || got.ID != "" {
		t.Fatalf("expected cancel, got (%+v, %v)", got, err)
	}

	// EOF cancels cleanly.
	in3 := lineinput.New(strings.NewReader(""), &errOut)
	got, err = c.pickThread(context.Background(), rows, in3)
	if err != nil || got.ID != "" {
		t.Fatalf("expected EOF cancel, got (%+v, %v)", got, err)
	}

	// Context cancellation propagates error.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	in4 := lineinput.New(strings.NewReader("a"), &errOut)
	if _, err := c.pickThread(ctx, rows, in4); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected canceled, got %v", err)
	}
}

func TestInteractiveModelPickerAndFallback(t *testing.T) {
	cat := models.Catalog{
		Provider: "claude",
		Options: []models.Option{
			{ID: models.Default, Label: "既定"},
			{ID: "opus", Label: "Claude Opus"},
			{ID: "sonnet", Label: "Claude Sonnet"},
		},
	}
	var out, errOut bytes.Buffer
	c := Client{
		ANSI: true,
		Out:  &out,
		Err:  &errOut,
		Raw:  func() (func(), error) { return func() {}, nil },
	}
	// Select a model by typing "opus" + Enter.
	p, m, err := c.pickModel(context.Background(), cat, "sonnet", lineinput.New(strings.NewReader("opus\r"), &errOut))
	if err != nil || p != "claude" || m != "opus" {
		t.Fatalf("got (%q, %q, %v)", p, m, err)
	}
	// Switch CLI by selecting Codex (first item) with Enter.
	p, m, err = c.pickModel(context.Background(), cat, "", lineinput.New(strings.NewReader("\r"), &errOut))
	if err != nil || p != "codex" || m != models.Default {
		t.Fatalf("got (%q, %q, %v)", p, m, err)
	}
	// Cancel returns empty provider.
	p, m, err = c.pickModel(context.Background(), cat, "sonnet", lineinput.New(strings.NewReader("\x03"), &errOut))
	if err != nil || p != "" || m != "" {
		t.Fatalf("got (%q, %q, %v)", p, m, err)
	}
	// Raw mode failure falls back to numeric prompt seamlessly.
	c.Raw = func() (func(), error) { return nil, errors.New("not a tty") }
	p, m, err = c.pickModel(context.Background(), cat, "sonnet", lineinput.New(strings.NewReader("2\n"), &errOut))
	if err != nil || p != "claude" || m != models.Default {
		t.Fatalf("fallback got (%q, %q, %v)", p, m, err)
	}

	// truncateCells strictly honors maxWidth (including ellipsis and wide runes).
	for _, tc := range []struct {
		s   string
		max int
	}{
		{"abcdef", 4},
		{"あいうえお", 5},
		{"short", 10},
		{"x", 0},
	} {
		got := truncateCells(tc.s, tc.max)
		if w := lineinput.VisibleWidth(got); w > tc.max {
			t.Errorf("truncateCells(%q, %d) = %q (width %d > %d)", tc.s, tc.max, got, w, tc.max)
		}
	}
}
