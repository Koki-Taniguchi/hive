package lineinput

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
)

func BenchmarkEditorRender(b *testing.B) {
	s := editState{
		prompt: "auto › ", width: 91, chrome: true, ansi: true,
		footer: "✦ orch · ctx 10%\n▸▸ auto mode on",
	}
	s.setText(strings.Repeat("resize 日本語 ", 12))
	b.ReportAllocs()
	for b.Loop() {
		s.render(io.Discard)
	}
}

func TestRuneWidthAndVisibleWidth(t *testing.T) {
	if RuneWidth('a') != 1 || RuneWidth('あ') != 2 || RuneWidth('😀') != 2 || RuneWidth('✅') != 2 || RuneWidth('✓') != 1 || RuneWidth('\u0301') != 0 || RuneWidth(0) != 0 {
		t.Fatal("unexpected rune widths")
	}
	styled := "\033[1;36m[新規 claude]\033[0m › "
	if got := VisibleWidth(styled); got != len("[")+4+len(" claude]")+len(" ")+1+len(" ") {
		t.Fatalf("VisibleWidth(%q) = %d", styled, got)
	}
}

func TestKeyDecoderSequences(t *testing.T) {
	raw := strings.Join([]string{
		"a", "あ",
		"\r", "\n", "\x7f", "\t",
		"\x01", "\x02", "\x03", "\x04", "\x05", "\x06", "\x0b", "\x0c", "\x0e", "\x10", "\x15", "\x17",
		"\x07", // ignored control char -> KeyNone
		"\x1b\r", "\x1bb", "\x1bf", "\x1bx",
		"\x1bOA", "\x1bOB", "\x1bOC", "\x1bOD", "\x1bOH", "\x1bOF", "\x1bOZ",
		"\x1b[A", "\x1b[B", "\x1b[C", "\x1b[D", "\x1b[Z", "\x1b[H", "\x1b[F", "\x1b[3~", "\x1b[5~", "\x1b[6~",
		"\x1b[1;5D", "\x1b[1;5C", "\x1b[13;2u", "\x1b[200~", "\x1b[201~", "\x1b[99Z",
	}, "")
	dec := NewKeyDecoder(bufio.NewReader(strings.NewReader(raw)))
	want := []Key{
		{Kind: KeyRune, Rune: 'a'}, {Kind: KeyRune, Rune: 'あ'},
		{Kind: KeyEnter}, {Kind: KeyAltEnter}, {Kind: KeyBackspace}, {Kind: KeyTab},
		{Kind: KeyCtrlA}, {Kind: KeyCtrlB}, {Kind: KeyCtrlC}, {Kind: KeyCtrlD}, {Kind: KeyCtrlE},
		{Kind: KeyCtrlF}, {Kind: KeyCtrlK}, {Kind: KeyCtrlL}, {Kind: KeyCtrlN}, {Kind: KeyCtrlP},
		{Kind: KeyCtrlU}, {Kind: KeyCtrlW},
		{Kind: KeyNone},
		{Kind: KeyAltEnter}, {Kind: KeyWordLeft}, {Kind: KeyWordRight}, {Kind: KeyEscape},
		{Kind: KeyUp}, {Kind: KeyDown}, {Kind: KeyRight}, {Kind: KeyLeft}, {Kind: KeyHome}, {Kind: KeyEnd}, {Kind: KeyNone},
		{Kind: KeyUp}, {Kind: KeyDown}, {Kind: KeyRight}, {Kind: KeyLeft}, {Kind: KeyBackTab}, {Kind: KeyHome}, {Kind: KeyEnd}, {Kind: KeyDelete}, {Kind: KeyPageUp}, {Kind: KeyPageDown},
		{Kind: KeyWordLeft}, {Kind: KeyWordRight}, {Kind: KeyAltEnter}, {Kind: KeyPasteStart}, {Kind: KeyPasteEnd}, {Kind: KeyNone},
	}
	for i, w := range want {
		got, err := dec.Next(context.Background())
		if err != nil || got != w {
			t.Fatalf("step %d: got (%v, %v), want %v", i, got, err, w)
		}
	}
	if _, err := dec.Next(context.Background()); !errors.Is(err, io.EOF) {
		t.Fatalf("expected EOF, got %v", err)
	}

	// Standalone Escape and truncated sequences at EOF.
	for _, seq := range []string{"\x1b", "\x1bO", "\x1b["} {
		d := NewKeyDecoder(bufio.NewReader(strings.NewReader(seq)))
		k, err := d.Next(context.Background())
		if err != nil || k.Kind != KeyEscape {
			t.Fatalf("seq %q: got (%v, %v)", seq, k, err)
		}
	}

	// Overlong CSI sequence terminates with KeyNone.
	overlong := "\x1b[" + strings.Repeat("1", 40)
	d := NewKeyDecoder(bufio.NewReader(strings.NewReader(overlong)))
	if k, err := d.Next(context.Background()); err != nil || k.Kind != KeyNone {
		t.Fatalf("overlong CSI: got (%v, %v)", k, err)
	}

	// Cancelled context.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := NewKeyDecoder(bufio.NewReader(strings.NewReader("a"))).Next(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected canceled, got %v", err)
	}
}

func TestKeyDecoderBlocksUntilCancel(t *testing.T) {
	pr, pw := io.Pipe()
	defer pw.Close()
	defer pr.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	d := NewKeyDecoder(bufio.NewReader(pr))
	if _, err := d.Next(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	// Cancel while blocked in ReadRune.
	ctx2, cancel2 := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := d.Next(ctx2)
		done <- err
	}()
	cancel2()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
}

func TestKeyDecoderReadErrors(t *testing.T) {
	errBoom := errors.New("boom")
	for _, prefix := range []string{"\x1bO", "\x1b["} {
		d := NewKeyDecoder(bufio.NewReader(io.MultiReader(strings.NewReader(prefix), errReader{err: errBoom})))
		if _, err := d.Next(context.Background()); !errors.Is(err, errBoom) {
			t.Fatalf("prefix %q: got %v", prefix, err)
		}
	}
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

func newTestEditor(input string) (*Editor, *bytes.Buffer, *int) {
	var out bytes.Buffer
	restored := 0
	ed := &Editor{
		Reader: New(strings.NewReader(input), &out),
		Out:    &out,
		Raw: func() (func(), error) {
			return func() { restored++ }, nil
		},
		Width: func() int { return 40 },
		ANSI:  true,
	}
	return ed, &out, &restored
}

func TestEditorFallbackToCookedMode(t *testing.T) {
	var out bytes.Buffer
	ed := &Editor{Reader: New(strings.NewReader("hello\n"), &out), Out: &out}
	got, err := ed.Edit(context.Background(), "> ")
	if err != nil || got != "hello" || out.String() != "> " {
		t.Fatalf("got (%q, %v, %q)", got, err, out.String())
	}

	out.Reset()
	ed2 := &Editor{
		Reader: New(strings.NewReader("world\n"), &out),
		Out:    &out,
		Raw:    func() (func(), error) { return nil, errors.New("not a tty") },
	}
	got, err = ed2.Edit(context.Background(), "> ")
	if err != nil || got != "world" {
		t.Fatalf("got (%q, %v)", got, err)
	}
}

func TestEditorCursorEditingAndWideChars(t *testing.T) {
	// Type "hello 世界", move left 2, backspace space, Home, Right, Delete, End, Ctrl+W, type "world", Enter.
	seq := "hello 世界" + "\x1b[D\x1b[D" + "\x7f" + "\x01" + "\x1b[C" + "\x1b[3~" + "\x05" + "\x17" + "world\r"
	ed, _, restored := newTestEditor(seq)
	got, err := ed.Edit(context.Background(), "> ")
	if err != nil || got != "world" || *restored != 1 {
		t.Fatalf("got (%q, %v, restored=%d)", got, err, *restored)
	}

	// Word movement, Ctrl+K, Ctrl+U, Ctrl+D mid-line, Ctrl+L.
	seq2 := "alpha beta gamma" + "\x1bb\x1bb" + "\x0b" + "delta" + "\x1bf" + "\x01" + "\x04" + "\x0c" + "\x05\x15" + "done\r"
	ed2, out2, _ := newTestEditor(seq2)
	got2, err := ed2.Edit(context.Background(), "> ")
	if err != nil || got2 != "done" || !strings.Contains(out2.String(), "\033[2J\033[H") {
		t.Fatalf("got (%q, %v)", got2, err)
	}
}

func TestEditorMultilineAndBracketedPaste(t *testing.T) {
	// Backslash continuation + Alt+Enter + bracketed paste containing newlines and tab.
	seq := "line1\\\r" + "line2\x1b\r" + "\x1b[200~pasted1\r\tpasted2\x1b[201~" + "\r"
	ed, out, _ := newTestEditor(seq)
	got, err := ed.Edit(context.Background(), "> ")
	want := "line1\nline2\npasted1\n\tpasted2"
	if err != nil || got != want {
		t.Fatalf("got (%q, %v), want %q", got, err, want)
	}
	if !strings.Contains(out.String(), continuationPrompt) {
		t.Fatalf("expected continuation prompt in %q", out.String())
	}
}

func TestEditorHistoryNavigationAndDraftPreservation(t *testing.T) {
	ed, _, _ := newTestEditor("\x1b[A\x1b[A\x1b[B\x1b[B\r")
	ed.AddHistory("   ")
	ed.AddHistory("first")
	ed.AddHistory("first") // deduplicated
	ed.AddHistory("second")
	if !slices.Equal(ed.History(), []string{"first", "second"}) {
		t.Fatalf("history = %v", ed.History())
	}
	// Type draft, Up, Up (first), Down (second), Down (restores draft), Enter.
	ed.Reader = New(strings.NewReader("my draft\x1b[A\x1b[A\x1b[B\x1b[B\r"), ed.Out)
	got, err := ed.Edit(context.Background(), "> ")
	if err != nil || got != "my draft" {
		t.Fatalf("got (%q, %v)", got, err)
	}
	// Up twice selects "first" and submits it.
	ed.Reader = New(strings.NewReader("\x1b[A\x1b[A\r"), ed.Out)
	got, err = ed.Edit(context.Background(), "> ")
	if err != nil || got != "first" {
		t.Fatalf("got (%q, %v)", got, err)
	}
	// History cap check.
	for i := range maxHistory + 5 {
		ed.AddHistory(strings.Repeat("x", i%5+1) + string(rune('a'+i%26)) + string(rune('0'+i%10)))
	}
	if len(ed.History()) != maxHistory {
		t.Fatalf("len(history) = %d", len(ed.History()))
	}
}

func TestEditorTabCompletion(t *testing.T) {
	complete := func(prefix string) Completion {
		all := []string{"/memory", "/mention", "/model", "/help"}
		var matches []string
		for _, c := range all {
			if strings.HasPrefix(c, prefix) {
				matches = append(matches, c)
			}
		}
		return Completion{Start: 0, Candidates: matches}
	}
	// Ambiguous prefix "/m" -> expands LCP "/m", prints hints, then "o" + Tab completes "/model".
	ed, out, _ := newTestEditor("/m\to\t\r")
	ed.Complete = complete
	got, err := ed.Edit(context.Background(), "> ")
	if err != nil || got != "/model" {
		t.Fatalf("got (%q, %v)", got, err)
	}
	if !strings.Contains(out.String(), "/memory") || !strings.Contains(out.String(), "/mention") {
		t.Fatalf("expected hints in output: %q", out.String())
	}

	// Many candidates (>12) display overflow count, and non-ANSI hints render without SGR.
	ed2, out2, _ := newTestEditor("x\t\r")
	ed2.ANSI = false
	ed2.Width = nil // uses default 80
	ed2.Complete = func(string) Completion {
		many := make([]string, 15)
		for i := range many {
			many[i] = "xx" + string(rune('a'+i))
		}
		return Completion{Start: 0, Candidates: many}
	}
	got2, err := ed2.Edit(context.Background(), "> ")
	if err != nil || got2 != "xx" || !strings.Contains(out2.String(), "…(+3)") {
		t.Fatalf("got (%q, %v, %q)", got2, err, out2.String())
	}

	// No candidates / nil completer leaves buffer unchanged.
	ed3, _, _ := newTestEditor("hi\t\r")
	if got3, err := ed3.Edit(context.Background(), "> "); err != nil || got3 != "hi" {
		t.Fatalf("got (%q, %v)", got3, err)
	}
}

func TestEditorCtrlCCtrlDAndLongWrap(t *testing.T) {
	// Ctrl+C on non-empty line clears it.
	ed, out, _ := newTestEditor("abc\x03")
	got, err := ed.Edit(context.Background(), "> ")
	if err != nil || got != "" || !strings.Contains(out.String(), "^C") {
		t.Fatalf("got (%q, %v, %q)", got, err, out.String())
	}
	// Ctrl+C on empty line shows exit hint when OnCtrlC is unset.
	ed2, out2, _ := newTestEditor("\x03")
	got2, err := ed2.Edit(context.Background(), "> ")
	if err != nil || got2 != "" || !strings.Contains(out2.String(), "/exit") {
		t.Fatalf("got (%q, %v, %q)", got2, err, out2.String())
	}
	// OnCtrlC returning true exits with io.EOF; returning false clears input.
	edQuit, _, _ := newTestEditor("\x03")
	edQuit.OnCtrlC = func(empty bool) bool { return empty }
	if _, err := edQuit.Edit(context.Background(), "> "); !errors.Is(err, io.EOF) {
		t.Fatalf("expected EOF when OnCtrlC returns true, got %v", err)
	}
	edClear, outClear, _ := newTestEditor("draft\x03")
	edClear.OnCtrlC = func(empty bool) bool { return empty }
	if got, err := edClear.Edit(context.Background(), "> "); err != nil || got != "" || !strings.Contains(outClear.String(), "^C") {
		t.Fatalf("expected clear on non-empty Ctrl+C, got (%q, %v, %q)", got, err, outClear.String())
	}
	// Ctrl+D on empty line returns EOF.
	ed3, _, _ := newTestEditor("\x04")
	if _, err := ed3.Edit(context.Background(), "> "); !errors.Is(err, io.EOF) {
		t.Fatalf("expected EOF, got %v", err)
	}
	// Immediate EOF returns io.EOF.
	ed4, _, _ := newTestEditor("")
	if _, err := ed4.Edit(context.Background(), "> "); !errors.Is(err, io.EOF) {
		t.Fatalf("expected EOF, got %v", err)
	}
	// Line wrapping with wide runes and small width.
	ed5, _, _ := newTestEditor(strings.Repeat("あ", 25) + "\x1b[D\r")
	ed5.Width = func() int { return 20 }
	got5, err := ed5.Edit(context.Background(), "> ")
	if err != nil || got5 != strings.Repeat("あ", 25) {
		t.Fatalf("got (%q, %v)", got5, err)
	}
	if ed5.KeyDecoder() == nil {
		t.Fatal("KeyDecoder returned nil")
	}
	// MaxBytes guard in insertRune and replaceRange.
	st := editState{buf: []rune(strings.Repeat("a", MaxBytes)), cursor: MaxBytes}
	st.insertRune('b')
	if len(st.buf) != MaxBytes {
		t.Fatalf("insertRune exceeded MaxBytes: %d", len(st.buf))
	}
	st.replaceRange(0, 1, "bb")
	if len(st.buf) != MaxBytes {
		t.Fatalf("replaceRange exceeded MaxBytes: %d", len(st.buf))
	}
}

func TestEditorChromePlaceholderAndFooterInPackage(t *testing.T) {
	ed, out, _ := newTestEditor("hi\r")
	ed.Chrome = true
	ed.Placeholder = "依頼を入力してください（幅を超える長いプレースホルダー文字列です）"
	ed.Footer = func(int) string { return "codex · main" }
	got, err := ed.Edit(context.Background(), "› ")
	if err != nil || got != "hi" {
		t.Fatalf("got (%q, %v)", got, err)
	}
	if !strings.Contains(out.String(), strings.Repeat("─", 40)) || !strings.Contains(out.String(), "codex · main") {
		t.Fatalf("missing chrome or footer: %q", out.String())
	}

	ed2, out2, _ := newTestEditor("\x03")
	ed2.ANSI = false
	ed2.Chrome = true
	ed2.Placeholder = "hint"
	ed2.Footer = func(int) string { return "plain-footer" }
	if _, err := ed2.Edit(context.Background(), "› "); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out2.String(), "hint") || !strings.Contains(out2.String(), "plain-footer") {
		t.Fatalf("missing plain chrome/placeholder/footer: %q", out2.String())
	}

	// Shift+Tab triggers OnBackTab callback, refreshes prompt & multiline footer.
	toggled := false
	ed3, out3, _ := newTestEditor("\x1b[Zhi\r")
	ed3.Chrome = true
	ed3.OnBackTab = func() string {
		toggled = true
		return "auto › "
	}
	ed3.Footer = func(int) string {
		if toggled {
			return "line1\n▸▸ auto mode on"
		}
		return "line1\ndefault"
	}
	got3, err := ed3.Edit(context.Background(), "› ")
	if err != nil || got3 != "hi" || !toggled || !strings.Contains(out3.String(), "auto › ") || !strings.Contains(out3.String(), "▸▸ auto mode on") {
		t.Fatalf("backtab got (%q, %v, toggled=%v, out=%q)", got3, err, toggled, out3.String())
	}

	// Custom Echo replaces submitted line cleanly using \r\n.
	ed4, out4, _ := newTestEditor("hello\r")
	ed4.Chrome = true
	ed4.Echo = func(text string) string { return "USER: " + text + "\n" }
	got4, err := ed4.Edit(context.Background(), "› ")
	if err != nil || got4 != "hello" || !strings.Contains(out4.String(), "USER: hello\r\n") {
		t.Fatalf("echo got (%q, %v, out=%q)", got4, err, out4.String())
	}
}

func TestEditorResizeReflowAndExactMarginWrap(t *testing.T) {
	// Simulate narrowing the terminal pane mid-edit (120 -> 100 cols) before typing.
	// The first keystroke must move up 2 rows (past the reflowed 120-col top rule)
	// and redraw rules and footer at the new 100-col width.
	calls := 0
	var footerWidths []int
	ed, out, _ := newTestEditor("あいう\r")
	ed.Chrome = true
	ed.Width = func() int {
		calls++
		if calls <= 2 {
			return 120
		}
		return 100
	}
	ed.Footer = func(w int) string {
		footerWidths = append(footerWidths, w)
		return "footer"
	}
	got, err := ed.Edit(context.Background(), "auto › ")
	if err != nil || got != "あいう" {
		t.Fatalf("got (%q, %v)", got, err)
	}
	raw := out.String()
	// Initial render had 120-col rule; after resize, clear moved up 2 rows and redrew 100-col rules.
	if !strings.Contains(raw, "\r\033[2A\033[J") {
		t.Fatalf("expected reflow clear \\r\\033[2A\\033[J after narrowing, got %q", raw)
	}
	if !strings.Contains(raw, strings.Repeat("─", 100)) {
		t.Fatalf("expected updated 100-col rule after resize, got %q", raw)
	}
	if !slices.Contains(footerWidths, 100) {
		t.Fatalf("expected footer refreshed at width 100, got %v", footerWidths)
	}

	// Exact right-margin fill (col == width) must stay in pending-wrap on the same
	// row until a subsequent non-newline rune forces the wrap.
	var buf bytes.Buffer
	st := editState{
		prompt:      "> ",
		promptWidth: 2,
		width:       10,
		chrome:      true,
		buf:         []rune("12345678"), // 2 + 8 == 10 (exact right margin)
		cursor:      8,
	}
	st.render(&buf)
	if st.cursorRow != 1 {
		t.Fatalf("exact-margin cursorRow = %d, want 1", st.cursorRow)
	}
	// Cursor right before a wrapped character sits on the next row.
	st.buf = []rune("12345678X")
	st.cursor = 8
	buf.Reset()
	st.render(&buf)
	if st.cursorRow != 2 {
		t.Fatalf("pre-wrapped cursorRow = %d, want 2", st.cursorRow)
	}
	// Reflow helper covers newline, wide-char wrap, pending-wrap, and narrow prompt.
	st2 := editState{
		promptWidth: 12,
		width:       30,
		chrome:      true,
		buf:         []rune("abcdef\nあいうえおかきくけこX"),
		cursor:      len([]rune("abcdef\nあいうえおかきくけこ")),
	}
	if r := st2.cursorRowAtWidth(10); r < 4 {
		t.Fatalf("cursorRowAtWidth(10) = %d, expected >= 4", r)
	}
	if wrappedRows(0, 10) != 1 || wrappedRows(10, 0) != 1 {
		t.Fatal("wrappedRows edge case failed")
	}
}

func TestEditorResizeWhileWaitingForInput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, w := io.Pipe()
		defer r.Close()
		defer w.Close()
		cols := 100
		resize := make(chan struct{}, 1)
		ed, out, restore := newTestEditor("")
		ed.Reader = New(r, out)
		ed.Chrome = true
		ed.Width = func() int { return cols }
		ed.Resize = resize
		ed.Footer = func(width int) string { return strings.Repeat("f", width) }
		ed.Popup = func(string) Popup {
			return Popup{Title: "Commands", Items: []PopupItem{
				{Label: "first", Insert: "first", Description: "a long description"},
				{Label: "second", Insert: "選択", Submit: true, Description: "another description"},
			}}
		}
		done := make(chan result, 1)
		go func() {
			text, err := ed.Edit(context.Background(), "running (steer) › ")
			done <- result{text, err}
		}()
		synctest.Wait()
		io.WriteString(w, "/\x1b[B")
		synctest.Wait()
		for _, width := range []int{12, 47, 128} {
			out.Reset()
			cols = width
			resize <- struct{}{}
			synctest.Wait()
			frame := out.String()
			if strings.Count(frame, strings.Repeat("─", width)) != 2 || !strings.Contains(frame, strings.Repeat("f", width)) ||
				!strings.Contains(frame, "▸ second") || !strings.Contains(frame, "/") {
				t.Fatalf("idle resize at %d lost the selection or frame: %q", width, frame)
			}
			if width == 12 && !strings.HasPrefix(frame, "\r\033[10A\033[J") {
				t.Fatalf("expected reflow of the rule and previous prompt: %q", frame)
			}
			out.Reset()
			resize <- struct{}{}
			synctest.Wait()
			if out.Len() != 0 {
				t.Fatal("unchanged width repainted")
			}
		}
		close(resize)
		synctest.Wait()
		io.WriteString(w, "\r")
		got := <-done
		if got.err != nil || got.text != "選択" || *restore != 1 {
			t.Fatalf("after resize: %+v, restored %d times", got, *restore)
		}
	})
}

func TestResizePreservesMultilinePasteAndCursor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, w := io.Pipe()
		defer r.Close()
		defer w.Close()
		ed, out, _ := newTestEditor("")
		cols := 32
		events := make(chan struct{}, 1)
		ed.Reader, ed.Chrome, ed.Resize = New(r, out), true, events
		ed.Width = func() int { return cols }
		done := make(chan result, 1)
		go func() {
			text, err := ed.EditWithInitial(context.Background(), "› ", "abc\n日本語")
			done <- result{text, err}
		}()
		synctest.Wait()
		io.WriteString(w, "\x1b[D\x1b[200~貼")
		synctest.Wait()
		out.Reset()
		cols = 8
		events <- struct{}{}
		synctest.Wait()
		if !strings.Contains(out.String(), "日本語") || strings.Contains(out.String(), "貼") {
			t.Fatalf("resize exposed a partial paste or dropped text: %q", out.String())
		}
		io.WriteString(w, "付\x1b[201~\r")
		if got := <-done; got.err != nil || got.text != "abc\n日本貼付語" {
			t.Fatalf("pasted at wrong cursor: %+v", got)
		}
	})
}

func TestInputLayoutNarrowAndWideRunes(t *testing.T) {
	for _, tc := range []struct {
		buf              string
		cursor, row, col int
	}{
		{"12345漢", 5, 1, 0},
		{"123456", 6, 0, 7},
		{"123456\u0301x", 7, 1, 0},
		{"123456\n字", 7, 1, 2},
	} {
		st := editState{promptWidth: 2, width: 8, buf: []rune(tc.buf), cursor: tc.cursor}
		if r, c, _ := st.inputLayout(8); r != tc.row || c != tc.col {
			t.Errorf("layout of %q: got (%d,%d), want (%d,%d)", tc.buf, r, c, tc.row, tc.col)
		}
	}
	for width := 1; width <= 24; width++ {
		st := editState{width: width, prompt: "long prompt › ", histSearch: true, chrome: true}
		st.setText("a\nb")
		st.render(io.Discard)
		if st.promptWidth >= width {
			t.Errorf("prompt overflows %d cells", width)
		}
		for _, items := range [][]PopupItem{nil, {{Label: "long title", Description: "description"}}} {
			st.popup = Popup{Title: "Menu", Items: items}
			var b strings.Builder
			st.renderPopup(&b)
			for line := range strings.SplitSeq(b.String(), "\r\n") {
				if VisibleWidth(line) > width {
					t.Errorf("popup overflows %d cells: %q", width, line)
				}
			}
		}
	}
}

func TestArrowsMoveBetweenDisplayedRows(t *testing.T) {
	for name, tt := range map[string]struct {
		width      int
		keys, want string
	}{
		"up":              {80, "abc\x1b\rde\x1b[A!\r", "ab!c\nde"},
		"up to a shorter": {80, "a\x1b\rdef\x1b[A!\r", "a!\ndef"},
		"up over a blank": {80, "abc\x1b\r\x1b\rx\x1b[A\x1b[A!\r", "!abc\n\nx"},
		"down":            {80, "abc\x1b\rde\x1b[A\x1b[B!\r", "abc\nde!"},
		"then history":    {80, "abc\x1b\rde\x1b[A\x1b[A!\r", "old\ntext!"},
		"and back":        {80, "abc\x1b\rde\x1b[A\x1b[A\x1b[B!\r", "abc\nde!"},
		"wrapped":         {12, "0123456789abcdef\x1b[A!\r", "0123!456789abcdef"},
		"wide":            {80, "日本語\x1b\rab\x1b[A!\r", "日!本語\nab"},
	} {
		t.Run(name, func(t *testing.T) {
			ed, _, _ := newTestEditor(tt.keys)
			ed.Width = func() int { return tt.width }
			ed.AddHistory("old\ntext")
			if got, err := ed.Edit(t.Context(), "> "); err != nil || got != tt.want {
				t.Fatalf("%q %v", got, err)
			}
		})
	}
}
