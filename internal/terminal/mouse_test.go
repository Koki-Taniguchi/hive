package terminal

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/lineinput"
)

func TestMouseCopiesOnlyACompletedDrag(t *testing.T) {
	var out bytes.Buffer
	var copies []string
	c := Client{Out: &out, Err: &out, ANSI: true, Width: func() int { return 70 }, Height: func() int { return 24 },
		Raw: func() (func(), error) { return func() {}, nil }, CopySelection: func(text string) { copies = append(copies, text) }}
	seq := "\033[12;2R日本語abc" +
		"\033[<0;3;12M\033[<0;3;12m" + // a click changes nothing
		"\033[<0;3;12M\033[<32;6;12M\033[<0;6;12m" +
		"\033[200~\033[<0;3;12M\033[<0;6;12m\033[201~" + // not a mouse gesture
		"\003\004"
	if err := c.repl(t.Context(), launch{dir: testProject, skip: true}, lineinput.New(strings.NewReader(seq), &out)); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(copies, []string{"日本"}) {
		t.Fatalf("clipboard %q", copies)
	}
	got := out.String()
	if !strings.Contains(got, "\033[7m日本\033[0m") || !strings.Contains(got, "\033[6n") || strings.Count(got, mouseOn) != strings.Count(got, mouseOff) {
		t.Fatalf("unbalanced gesture %q", got)
	}
}

func TestSelectionDuringStreamingAndScroll(t *testing.T) {
	var out bytes.Buffer
	var copies []string
	width := 20
	c := Client{Out: &out, Err: &out, ANSI: true, Height: func() int { return 6 }, Width: func() int { return width },
		Raw: func() (func(), error) { return func() {}, nil }, CopySelection: func(text string) { copies = append(copies, text) }}
	s := c.trackSelection()
	restore, err := s.enable()
	if err != nil {
		t.Fatal(err)
	}
	defer restore()
	w := c.Out.(*selectionWriter)
	fmt.Fprint(c.Out, "one\ntwo\nthree\nfour\nfive\nsix\n")
	w.WriteFrame("form", "form", 0, 1)
	s.handle(lineinput.Key{Kind: lineinput.KeyPosition, Y: 5})
	mouse := func(btn, x, y int, up bool) {
		s.handle(lineinput.Key{Kind: lineinput.KeyMouse, Button: btn, X: x, Y: y, Release: up})
	}
	mouse(0, 0, 3, false)
	mouse(32, 3, 3, false)
	fmt.Fprintln(c.Err, "stream")
	if strings.Contains(out.String(), "stream") {
		t.Error("stream replaced highlighted selection")
	}
	mouse(0, 3, 3, true)
	if !strings.HasSuffix(out.String(), "stream\n") || !slices.Equal(copies, []string{"five"}) {
		t.Fatal(out.String(), copies)
	}
	w.WriteFrame("form", "form", 0, 1)
	mouse(64, 0, 1, false)
	mouse(0, 2, 0, false)
	mouse(0, 0, 0, true)
	if !slices.Equal(copies, []string{"five", "one"}) {
		t.Fatal(copies)
	}
	mouse(65, 0, 0, false)
	if s.overlay {
		t.Fatal("did not return to live output")
	}
	mouse(64, 0, 0, false)
	if !s.handle(lineinput.Key{Kind: lineinput.KeyEscape}) || s.overlay {
		t.Fatal("Esc did not dismiss scrollback")
	}
	mouse(0, 0, 0, false)
	width = 7
	w.WriteFrame("new", "new", 0, 1)
	mouse(0, 3, 0, true)
	mouse(0, 99, 1, false)
	if s.view != nil || len(copies) != 2 {
		t.Fatal("resize should cancel selection")
	}
	fmt.Fprint(c.Out, "\033[2J\033[H")
	if len(s.history) != 0 {
		t.Fatal("clear retained history")
	}
	w.WriteFrame("x", "x", 0, 1)
	fmt.Fprint(w, "\r\n")
	if !slices.Equal(s.history, []string{"x"}) {
		t.Fatal(s.history)
	}
}

func TestCopyCells(t *testing.T) {
	data := "\033]0;title\a\033[31m日\u0301本語\033[0mab \n\033]0;secret\033\\X\tY\u202e"
	plain := plainSelection(data)
	if plain != "日\u0301本語ab \nX\tY" {
		t.Fatalf("unsanitized copy %q", plain)
	}
	rows := wrapSelection(nil, "日\u0301本語ab ", 5)
	rows = wrapSelection(rows, "X\tY", 5)
	if got := selectedText(rows, 5, screenPoint{4, 2}, screenPoint{1, 0}); got != "日\u0301本語ab\nX   Y" {
		t.Fatalf("wrapped/wide selection %q", got)
	}
	if got := selectedText(rows, 5, screenPoint{2, 0}, screenPoint{3, 0}); got != "本" {
		t.Fatal(got)
	}
	if got := selectedText(rows, 5, screenPoint{0, 0}, screenPoint{0, 0}); got != "" {
		t.Fatal(got)
	}
	if got, _ := layoutSelection(nil, "12345678", 3); got != 3 {
		t.Fatal(got)
	}
}

func TestSelectionBoundedAndOptional(t *testing.T) {
	c := Client{ANSI: true, Raw: func() (func(), error) { return nil, errors.New("no tty") }, Height: func() int { return 20 }, Out: io.Discard, Err: io.Discard}
	if c.trackSelection() != nil {
		t.Fatal("missing clipboard adapter")
	}
	c.CopySelection = func(string) {}
	s := c.trackSelection()
	if _, err := s.enable(); err == nil {
		t.Fatal("no tty")
	}
	s.record(strings.Repeat("x\n", maxSelectionLines+10))
	if len(s.history) != maxSelectionLines {
		t.Fatal(len(s.history))
	}
	large := strings.Repeat("x", maxSelectionBytes+1)
	s.record(large)
	if s.partial != "" {
		t.Fatal("unbounded partial")
	}
	s.record(large + "\n")
	if len(s.history) != 0 {
		t.Fatal("unbounded line")
	}
	s.snapshot()
	_, _ = c.Out.(*selectionWriter).emit(large)
	if s.view != nil {
		t.Fatal("unbounded held output")
	}
}
