package terminal

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/lineinput"
)

func TestScrollRetainsStylesWhileClipboardIsPlain(t *testing.T) {
	var out bytes.Buffer
	var copied string
	c := Client{Out: &out, Err: &out, ANSI: true, Width: func() int { return 24 }, Height: func() int { return 5 }, Raw: func() (func(), error) { return func() {}, nil }, CopySelection: func(s string) { copied = s }}
	screen := c.trackSelection()
	writer := c.Out.(*selectionWriter)
	const red = "\033[31m"
	const green = "\033[38;2;1;220;30m"
	const commands = "\033]52;c;never-copy\a\033[20A\033]0;hidden\033\\\033]8;;https://url.example\a"
	for _, b := range []byte(red + "あい" + ansiReset + " / " + green + "done\nstill green" + ansiReset + "\n" + commands + "row3\nrow4\nrow5\nrow6\nrow7\n") {
		writer.Write([]byte{b})
	}
	writer.WriteFrame("panel", red+"draft"+ansiReset, 0, 1)
	out.Reset()
	mouse := func(button, x, y int, release bool) {
		screen.handle(lineinput.Key{Kind: lineinput.KeyMouse, Button: button, X: x, Y: y, Release: release})
	}
	mouse(64, 0, 0, false)
	got := out.String()
	for _, want := range []string{syncStart, "\033[?1049h", red + "あい", green + "done", green + "still green", syncEnd} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in %q", want, got)
		}
	}
	for _, bad := range []string{"\033[2J", "\033]", "never-copy", "url.example", "hidden", "\033[20A"} {
		if strings.Contains(got, bad) {
			t.Fatal(got)
		}
	}
	out.Reset()
	mouse(64, 0, 0, false)
	if out.Len() != 0 {
		t.Fatalf("unnecessary repaint %q", out.String())
	}
	mouse(0, 1, 0, false)
	mouse(32, 9, 0, false)
	if s := out.String(); !strings.Contains(s, red+"\033[7mあい") || !strings.Contains(s, green+"\033[7mdon") || strings.Contains(s, "still green") {
		t.Fatalf("selected rows %q", s)
	}
	out.Reset()
	mouse(0, 9, 0, true)
	if copied != "あい / don" || !strings.Contains(out.String(), green+"done") {
		t.Fatalf("copy %q, paint %q", copied, out.String())
	}
	mouse(65, 0, 0, false)
	if !strings.Contains(out.String(), "\033[?1049l") {
		t.Fatal(out.String())
	}
	screen.snapshot()
	row := screen.view[len(screen.view)-1]
	if row.text != "draft" || len(row.spans) != 1 || row.spans[0].sgr != red {
		t.Fatal(row)
	}
}

func TestSelectionStyleWrapAndFilters(t *testing.T) {
	const cyan = "\033[38:2::20:30:40m"
	rows := wrapSelection(nil, cyan+"日本語a\033[mb", 4)
	if len(rows) != 2 || rows[0].text != "日本" || rows[1].text != "語ab" {
		t.Fatal(rows)
	}
	var b strings.Builder
	rows[1].paint(&b, 0, len("語"))
	if b.String() != cyan+"\033[7m語"+ansiReset+cyan+"a"+ansiReset+"b" {
		t.Fatalf("%q", b.String())
	}
	if got := selectedText(rows, 4, screenPoint{0, 0}, screenPoint{3, 1}); got != "日本語ab" {
		t.Fatal(got)
	}
	var filter selectionFilter
	for _, bad := range []string{"\033[?123m", "\033[99 m", "\033[" + strings.Repeat("3", 60) + "m", "\033Pprivate\033\\", "\033]title\033xmore\a"} {
		if got := filter.clean(bad+"ok", true); got != "ok" {
			t.Errorf("%q -> %q", bad, got)
		}
	}
	for _, raw := range []string{"\033[1m調査\033[0m", "text\tmore\033[0m", "\033[7mA\033[27m"} {
		var f selectionFilter
		if got := f.clean(raw, true); got != raw {
			t.Fatal(got)
		}
	}
	_, carry := layoutSelection(nil, strings.Repeat("\033[1m", 80), 10)
	if len(carry) != 128 {
		t.Fatal(len(carry))
	}
	var out bytes.Buffer
	screen := &selectionScreen{cols: 8, rows: 3, out: &out}
	w := &selectionWriter{screen, &out}
	fmt.Fprint(w, cyan+"before\n")
	fmt.Fprint(w, "\033[2Jafter\n")
	if len(screen.history) != 1 || screen.history[0] != "after" {
		t.Fatal(screen.history)
	}
	screen.snapshot()
	screen.first = 0
	screen.paint()
	if strings.Contains(out.String()[strings.Index(out.String(), syncStart):], cyan) {
		t.Error("clear leaked previous SGR")
	}
}
