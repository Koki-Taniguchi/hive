package lineinput

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	maxHistory         = 200
	continuationPrompt = "  "
)

// Completion reports candidates for the current input prefix up to the cursor.
// Start is the rune index in the buffer where the replacement begins.
type Completion struct {
	Start      int
	Candidates []string
}

// Editor provides raw-mode line editing with history, multiline/bracketed-paste
// support, wide-character cursor tracking, and Tab completion. It shares the
// underlying Reader so cooked-mode prompts (approvals, questions) never lose
// buffered bytes.
type Editor struct {
	Reader        *Reader
	Out           io.Writer
	Raw           func() (func(), error)
	Width         func() int
	Resize        <-chan struct{}
	Complete      func(prefix string) Completion
	Popup         func(prefix string) Popup
	PopupChanged  <-chan struct{}
	FooterChanged <-chan struct{}
	// Above returns what to print over the input box after AboveChanged, or nil.
	AboveChanged <-chan struct{}
	Above        func() func()
	OnBackTab    func() (prompt string)
	OnCtrlC      func(empty bool) (quit bool)
	OnEvent      func(Key) bool
	IsFile       func(path string) bool // pasted images stay paths without it
	Echo         func(text string) string
	Placeholder  string
	// ShellPrompt replaces the prompt and the leading "!" of a shell command.
	ShellPrompt string
	Footer      func(width int) string
	Chrome      bool
	ANSI        bool

	history         []string
	pending         *editState
	lastPasted      bool
	lastTypedPrefix bool
	typingShell     bool
}

// TypingShell reports whether the input box holds a "!" command, for Footer.
func (e *Editor) TypingShell() bool { return e.typingShell }

// LastPasted reports whether the most recently submitted line contained any
// bracketed-paste input.
func (e *Editor) LastPasted() bool {
	return e != nil && e.lastPasted
}

// TypedPrefixBeforePaste reports whether the last submission had a leading
// character entered separately from its pasted text.
func (e *Editor) TypedPrefixBeforePaste() bool { return e != nil && e.lastTypedPrefix }

// AddHistory records a non-empty prompt into the navigation ring.
func (e *Editor) AddHistory(entry string) {
	if strings.TrimSpace(entry) == "" {
		return
	}
	if len(e.history) > 0 && e.history[len(e.history)-1] == entry {
		return
	}
	e.history = append(e.history, entry)
	if len(e.history) > maxHistory {
		e.history = e.history[len(e.history)-maxHistory:]
	}
}

// History returns a copy of recorded prompts from oldest to newest.
func (e *Editor) History() []string {
	return slices.Clone(e.history)
}

// KeyDecoder returns a decoder attached to the shared input buffer.
func (e *Editor) KeyDecoder() *KeyDecoder {
	return &KeyDecoder{r: e.Reader.in}
}

// Edit displays prompt and reads one submission. When Raw is unavailable or
// fails, it falls back cleanly to cooked-mode ReadLine.
func (e *Editor) Edit(ctx context.Context, prompt string) (string, error) {
	return e.EditWithInitial(ctx, prompt, "")
}

// EditWithInitial displays prompt pre-populated with initial text when raw
// mode is active.
func (e *Editor) EditWithInitial(ctx context.Context, prompt, initial string) (string, error) {
	e.lastPasted, e.lastTypedPrefix = false, false
	if e.Raw == nil {
		fmt.Fprint(e.Out, prompt)
		return e.Reader.ReadLine(ctx)
	}
	restore, err := e.Raw()
	if err != nil {
		fmt.Fprint(e.Out, prompt)
		return e.Reader.ReadLine(ctx)
	}
	defer restore()

	dec := e.KeyDecoder()
	st := e.pending
	e.pending = nil
	if st == nil {
		st = &editState{}
	}
	st.prompt, st.shellPrompt, st.placeholder = prompt, e.ShellPrompt, e.Placeholder
	st.queuedImages = ""
	st.frame = editFrame{}
	st.ansi, st.chrome = e.ANSI, e.Chrome
	st.width, st.histIdx = TerminalWidth(e.Width), len(e.history)
	st.header = ""
	if initial != "" {
		// A failed send may return a queued message for editing while
		// the user already has an unfinished draft.
		if len(st.buf) > 0 {
			initial += "\n" + st.expandPastes()
		}
		st.setText(initial)
	}
	if e.typingShell = st.shell(); e.typingShell {
		st.cursor = max(1, st.cursor)
	}
	st.footer = e.footerText(st.width)
	dec.Resize = e.Resize
	dec.Redraw = e.FooterChanged
	if e.FooterChanged != nil {
		// Keep reset countdowns current even while the user is idle.
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		dec.tick = ticker.C
	}
	dec.OnRedraw = func() {
		if footer := e.footerText(st.width); footer != st.footer {
			st.footer = footer
			st.render(e.Out)
		}
	}
	dec.Updates = e.PopupChanged
	dec.OnUpdate = func() {
		if !st.pasting && !st.histSearch && !st.popupDismissed && e.reloadPopup(st) {
			st.render(e.Out)
		}
	}
	dec.Above = e.AboveChanged
	dec.OnAbove = func() {
		if show := e.Above(); show != nil {
			io.WriteString(e.Out, "\033[?2026h") // one frame, where supported
			st.clear(e.Out)
			show()
			st.render(e.Out)
			io.WriteString(e.Out, "\033[?2026l")
		}
	}
	dec.OnResize = func() {
		// A new height alone can also move the input box.
		if v, ok := e.Out.(interface{ Resized() }); ok {
			v.Resized()
		}
		e.syncWidth(st)
		st.render(e.Out)
	}
	st.render(e.Out)

	for {
		k, err := dec.Next(ctx)
		if err != nil {
			st.hints, st.popup = nil, Popup{}
			st.leave(e.Out)
			return "", err
		}
		if !st.pasting && e.OnEvent != nil && e.OnEvent(k) {
			continue
		}
		if !st.pasting || k.Kind == KeyPasteEnd {
			e.syncWidth(st)
		}
		action := e.applyKey(st, k)
		if shell := st.shell(); shell != e.typingShell {
			e.typingShell = shell
			st.footer = e.footerText(st.width)
		}
		if e.typingShell {
			st.cursor = max(1, st.cursor) // "!" is the prompt
		}
		switch action {
		case editRedraw:
			st.render(e.Out)
		case editClear:
			if e.ANSI {
				fmt.Fprint(e.Out, "\033[2J\033[H")
			}
			st.cursorRow = 0
			st.frame = editFrame{}
			st.render(e.Out)
		case editSubmit:
			e.pending = st.savedDraft
			e.lastPasted = st.pasted
			e.lastTypedPrefix = st.pasted && st.pasteMin > 0
			st.hints = nil
			st.popup = Popup{}
			if e.Echo != nil && len(st.buf) > 0 {
				st.clear(e.Out)
				fmt.Fprint(e.Out, strings.ReplaceAll(e.Echo(string(st.buf)), "\n", "\r\n"))
			} else {
				st.chrome = false
				st.footer = ""
				st.placeholder = ""
				st.leave(e.Out)
			}
			return st.expandPastes(), nil
		case editEOF:
			st.clear(e.Out)
			return "", io.EOF
		case editInterrupt:
			e.pending = st.savedDraft
			empty := len(st.buf) == 0
			st.clear(e.Out)
			if e.pending == nil && e.OnCtrlC != nil && e.OnCtrlC(empty) {
				return "", io.EOF
			}
			if !empty {
				fmt.Fprint(e.Out, "^C\r\n")
			} else if e.OnCtrlC == nil {
				fmt.Fprint(e.Out, "Type /exit or press Ctrl+D to quit\r\n")
			}
			return "", nil
		}
	}
}

type editAction int

const (
	editNone editAction = iota
	editRedraw
	editClear
	editSubmit
	editEOF
	editInterrupt
)

// applyKey updates only the editing state. Idle and busy views own their
// rendering, submission and interrupt behavior.
func (e *Editor) applyKey(st *editState, k Key) editAction {
	if st.pasting {
		switch k.Kind {
		case KeyPasteEnd:
			st.pasting = false
			if st.histSearch {
				line, _, _ := strings.Cut(strings.TrimSpace(string(st.pasteBuf)), "\n")
				st.histQuery, st.pasteBuf = append(st.histQuery, []rune(line)...), nil
			} else {
				st.commitPaste(e.IsFile)
			}
			st.popupDismissed = false
			e.refreshPopup(st)
			return editRedraw
		case KeyEnter, KeyAltEnter:
			st.pasteBuf = append(st.pasteBuf, '\n')
		case KeyTab:
			st.pasteBuf = append(st.pasteBuf, '\t')
		case KeyRune:
			st.pasteBuf = append(st.pasteBuf, k.Rune)
		}
		return editNone
	}

	// Clear completion hint on the next keystroke unless Tab is pressed again.
	if k.Kind != KeyTab && len(st.hints) > 0 {
		st.hints = nil
	}

	if st.histSearch {
		switch k.Kind {
		case KeyEscape, KeyCtrlC:
			st.histSearch = false
			st.histQuery = nil
			st.popup = Popup{}
			return editRedraw
		case KeyEnter, KeyTab:
			st.acceptPopup(false)
			e.refreshPopup(st)
			return editRedraw
		case KeyUp, KeyCtrlP, KeyCtrlR:
			if len(st.popup.Items) > 0 {
				st.popupIdx = (st.popupIdx + 1) % len(st.popup.Items)
				return editRedraw
			}
		case KeyDown, KeyCtrlN:
			if len(st.popup.Items) > 0 {
				st.popupIdx = (st.popupIdx - 1 + len(st.popup.Items)) % len(st.popup.Items)
				return editRedraw
			}
		case KeyBackspace:
			if len(st.histQuery) > 0 {
				st.histQuery = st.histQuery[:len(st.histQuery)-1]
				e.refreshPopup(st)
				return editRedraw
			}
		case KeyCtrlU:
			st.histQuery = nil
			e.refreshPopup(st)
			return editRedraw
		case KeyPasteStart:
			st.pasting = true
		case KeyRune:
			st.histQuery = append(st.histQuery, k.Rune)
			e.refreshPopup(st)
			return editRedraw
		}
		return editNone
	}

	switch k.Kind {
	case KeyPasteStart:
		st.pasting = true
	case KeyEscape:
		if len(st.popup.Items) > 0 {
			st.popupDismissed = true
			st.popup = Popup{}
			st.popupIdx = 0
			return editRedraw
		}
		if st.savedDraft != nil {
			st.swapDraft(*st.savedDraft)
			return editRedraw
		}
		if st.shell() && len(st.buf) == 1 {
			st.deleteRange(0, 1)
			return editRedraw
		}
	case KeyCtrlR:
		st.histSearch = true
		st.histQuery = nil
		st.popupIdx = 0
		e.refreshPopup(st)
		return editRedraw
	case KeyEnter:
		if len(st.popup.Items) > 0 {
			submitNow := st.acceptPopup(true)
			if !submitNow {
				e.refreshPopup(st)
				return editRedraw
			}
		}
		if st.endsWithBackslash() {
			st.deleteRange(st.cursor-1, st.cursor)
			st.insertRune('\n')
			st.popupDismissed = false
			e.refreshPopup(st)
			return editRedraw
		}
		return editSubmit
	case KeyAltEnter:
		st.insertRune('\n')
		st.popupDismissed = false
		e.refreshPopup(st)
		return editRedraw
	case KeyRune:
		st.insertRune(k.Rune)
		st.popupDismissed = false
		e.refreshPopup(st)
		return editRedraw
	case KeyBackspace:
		if st.cursor > 0 {
			st.deleteRange(st.stepLeft(), st.cursor)
			st.popupDismissed = false
			e.refreshPopup(st)
			return editRedraw
		}
	case KeyDelete:
		if st.cursor < len(st.buf) {
			st.deleteRange(st.cursor, st.stepRight())
			st.popupDismissed = false
			e.refreshPopup(st)
			return editRedraw
		}
	case KeyCtrlD:
		if len(st.buf) == 0 {
			return editEOF
		}
		if st.cursor < len(st.buf) {
			st.deleteRange(st.cursor, st.stepRight())
			st.popupDismissed = false
			e.refreshPopup(st)
			return editRedraw
		}
	case KeyCtrlC:
		return editInterrupt
	case KeyLeft, KeyCtrlB:
		if st.cursor > 0 {
			st.cursor = st.stepLeft()
			e.refreshPopup(st)
			return editRedraw
		}
	case KeyRight, KeyCtrlF:
		if st.cursor < len(st.buf) {
			st.cursor = st.stepRight()
			e.refreshPopup(st)
			return editRedraw
		}
	case KeyHome, KeyCtrlA:
		st.cursor = st.lineStart()
		e.refreshPopup(st)
		return editRedraw
	case KeyEnd, KeyCtrlE:
		st.cursor = st.lineEnd()
		e.refreshPopup(st)
		return editRedraw
	case KeyWordLeft:
		st.cursor = st.prevWord()
		e.refreshPopup(st)
		return editRedraw
	case KeyWordRight:
		st.cursor = st.nextWord()
		e.refreshPopup(st)
		return editRedraw
	case KeyCtrlW:
		target := st.prevWord()
		if target < st.cursor {
			st.deleteRange(target, st.cursor)
			st.popupDismissed = false
			e.refreshPopup(st)
			return editRedraw
		}
	case KeyCtrlU:
		start := st.lineStart()
		if start < st.cursor {
			st.deleteRange(start, st.cursor)
			st.popupDismissed = false
			e.refreshPopup(st)
			return editRedraw
		}
	case KeyCtrlK:
		end := st.lineEnd()
		if st.cursor < end {
			st.deleteRange(st.cursor, end)
			st.popupDismissed = false
			e.refreshPopup(st)
			return editRedraw
		}
	case KeyCtrlL:
		return editClear
	case KeyUp, KeyCtrlP:
		if len(st.popup.Items) > 0 {
			st.popupIdx = (st.popupIdx - 1 + len(st.popup.Items)) % len(st.popup.Items)
			return editRedraw
		}
		if st.moveRow(-1) {
			return editRedraw
		}
		if len(e.history) > 0 && st.histIdx > 0 {
			if st.histIdx == len(e.history) {
				st.draft = string(st.buf)
				st.draftPasted = st.pasted
				st.draftPasteMin = st.pasteMin
				st.draftPastes = slices.Clone(st.pastes)
			}
			st.histIdx--
			st.setHistoryText(e.history[st.histIdx])
			st.popupDismissed = true
			st.popup = Popup{}
			return editRedraw
		}
	case KeyDown, KeyCtrlN:
		if len(st.popup.Items) > 0 {
			st.popupIdx = (st.popupIdx + 1) % len(st.popup.Items)
			return editRedraw
		}
		if st.moveRow(1) {
			return editRedraw
		}
		if st.histIdx < len(e.history) {
			st.histIdx++
			if st.histIdx == len(e.history) {
				st.buf = []rune(st.draft)
				st.cursor = len(st.buf)
				st.pasted = st.draftPasted
				st.pasteMin = st.draftPasteMin
				st.pastes = slices.Clone(st.draftPastes)
			} else {
				st.setHistoryText(e.history[st.histIdx])
			}
			st.popupDismissed = true
			st.popup = Popup{}
			return editRedraw
		}
	case KeyTab:
		if len(st.popup.Items) > 0 {
			st.acceptPopup(false)
			e.refreshPopup(st)
			return editRedraw
		}
		e.applyCompletion(st)
		return editRedraw
	case KeyBackTab:
		if e.OnBackTab != nil {
			if nextPrompt := e.OnBackTab(); nextPrompt != "" {
				st.prompt = nextPrompt
			}
			st.footer = e.footerText(st.width)
			e.refreshPopup(st)
			return editRedraw
		}
	}
	return editNone
}

func (e *Editor) footerText(width int) string {
	if e.Footer == nil {
		return ""
	}
	return e.Footer(width)
}

// syncWidth handles both resize notifications and the keystroke fallback.
// Measure reflow of the previous frame before replacing its dimensions.
func (e *Editor) syncWidth(st *editState) bool {
	w := TerminalWidth(e.Width)
	if w == st.width {
		return false
	}
	st.cursorRow = st.cursorRowAtWidth(w)
	st.width = w
	st.footer = e.footerText(w)
	return true
}

func (e *Editor) applyCompletion(st *editState) {
	if e.Complete == nil {
		return
	}
	prefix := string(st.buf[:st.cursor])
	comp := e.Complete(prefix)
	if len(comp.Candidates) == 0 || comp.Start < 0 || comp.Start > st.cursor {
		return
	}
	if len(comp.Candidates) == 1 {
		st.replaceRange(comp.Start, st.cursor, comp.Candidates[0])
		st.hints = nil
		return
	}
	lcp := longestCommonPrefix(comp.Candidates)
	if len([]rune(lcp)) > st.cursor-comp.Start {
		st.replaceRange(comp.Start, st.cursor, lcp)
	}
	st.hints = comp.Candidates
}

func longestCommonPrefix(items []string) string {
	first := []rune(items[0])
	n := len(first)
	for _, s := range items[1:] {
		r := []rune(s)
		n = min(n, len(r))
		for i := range n {
			if r[i] != first[i] {
				n = i
				break
			}
		}
	}
	return string(first[:n])
}

type editState struct {
	savedDraft     *editState
	prompt         string
	shellPrompt    string
	promptWidth    int
	width          int
	buf            []rune
	cursor         int
	histIdx        int
	draft          string
	draftPasted    bool
	draftPasteMin  int
	draftPastes    []pasteBlock
	pasting        bool
	pasted         bool
	pasteMin       int
	pasteBuf       []rune
	pasteSeq       int
	pastes         []pasteBlock
	queuedImages   string // labels in earlier follow-ups, which can be sent together with this one
	ansi           bool
	chrome         bool
	placeholder    string
	header         string
	footer         string
	hints          []string
	popup          Popup
	popupIdx       int
	popupDismissed bool
	histSearch     bool
	histQuery      []rune
	cursorRow      int
	frame          editFrame
}

func (s *editState) byteLen() int {
	n := 0
	for _, r := range s.buf {
		n += utf8.RuneLen(r)
	}
	return n
}

func (s *editState) insertRawRune(r rune) {
	if s.byteLen()+utf8.RuneLen(r) > MaxBytes {
		return
	}
	s.buf = append(s.buf, 0)
	copy(s.buf[s.cursor+1:], s.buf[s.cursor:])
	s.buf[s.cursor] = r
	s.cursor++
}

func (s *editState) insertRune(r rune) {
	if s.byteLen()+utf8.RuneLen(r) > MaxBytes {
		return
	}
	s.cursor = s.snapOutOfPaste(s.cursor, 1)
	if s.pasted && s.cursor <= s.pasteMin {
		s.pasteMin++
	}
	s.insertRawRune(r)
}

func (s *editState) deleteRange(start, end int) {
	if start >= end {
		return
	}
	s.buf = append(s.buf[:start], s.buf[end:]...)
	if s.pasted {
		if end <= s.pasteMin {
			s.pasteMin -= end - start
		} else if start < s.pasteMin {
			s.pasteMin = start
		}
	}
	if s.cursor > end {
		s.cursor -= end - start
	} else if s.cursor > start {
		s.cursor = start
	}
	s.clearPasteIfEmpty()
}

func (s *editState) setText(text string) {
	s.pastes = nil
	s.buf = []rune(s.collapseImages(text))
	s.cursor = len(s.buf)
}

func (s *editState) setHistoryText(text string) {
	s.setText(text)
	s.pasted, s.pasteMin = false, 0
}

func (s *editState) clearPasteIfEmpty() {
	if len(s.buf) == 0 {
		s.pasted, s.pasteMin = false, 0
		s.pastes = nil
	}
}

func (s *editState) replaceRange(start, end int, replacement string) {
	rep := []rune(replacement)
	next := make([]rune, 0, len(s.buf)-(end-start)+len(rep))
	next = append(next, s.buf[:start]...)
	next = append(next, rep...)
	next = append(next, s.buf[end:]...)
	if len(string(next)) > MaxBytes {
		return
	}
	if s.pasted {
		delta := len(rep) - (end - start)
		if end <= s.pasteMin {
			s.pasteMin += delta
		} else if start < s.pasteMin {
			s.pasteMin = start
		}
	}
	s.buf = next
	s.cursor = start + len(rep)
}

func (s *editState) endsWithBackslash() bool {
	return s.cursor > 0 && s.cursor == len(s.buf) && s.buf[s.cursor-1] == '\\'
}

// shell reports a "!" command, whose "!" is displayed as the prompt.
func (s *editState) shell() bool {
	return s.shellPrompt != "" && len(s.buf) > 0 && s.buf[0] == '!'
}

// start is where the text of the user begins. Behind an empty command it is 0,
// so that the next deletion removes the "!".
func (s *editState) start() int {
	if s.shell() && s.cursor > 1 {
		return 1
	}
	return 0
}

func (s *editState) lineStart() int {
	i := s.cursor
	for i > s.start() && s.buf[i-1] != '\n' {
		i--
	}
	return i
}

func (s *editState) lineEnd() int {
	i := s.cursor
	for i < len(s.buf) && s.buf[i] != '\n' {
		i++
	}
	return i
}

func (s *editState) prevWord() int {
	i := s.cursor
	for i > s.start() && unicode.IsSpace(s.buf[i-1]) {
		i--
	}
	for i > s.start() && !unicode.IsSpace(s.buf[i-1]) {
		i--
	}
	return s.snapOutOfPaste(i, -1)
}

func (s *editState) nextWord() int {
	i := s.cursor
	for i < len(s.buf) && !unicode.IsSpace(s.buf[i]) {
		i++
	}
	for i < len(s.buf) && unicode.IsSpace(s.buf[i]) {
		i++
	}
	return s.snapOutOfPaste(i, 1)
}

func (s *editState) clear(w io.Writer) {
	var b strings.Builder
	b.WriteByte('\r')
	if s.cursorRow > 0 {
		fmt.Fprintf(&b, "\033[%dA", s.cursorRow)
	}
	b.WriteString("\033[J")
	s.cursorRow = 0
	s.frame = editFrame{}
	if v, ok := w.(frameWriter); ok {
		v.WriteFrame(b.String(), "", 0, 0)
		return
	}
	fmt.Fprint(w, b.String())
}

// A screen that supports mouse selection needs the displayed rows separately
// from the instructions used to clear the previous frame and move the cursor.
type frameWriter interface {
	WriteFrame(output, visible string, cursorRow, rows int)
}

func (s *editState) writeRule(b *strings.Builder) {
	rule := strings.Repeat("─", s.width)
	if s.ansi {
		if s.shell() {
			b.WriteString("\033[35m")
		} else {
			b.WriteString("\033[2m")
		}
		b.WriteString(rule)
		b.WriteString("\033[0m")
	} else {
		b.WriteString(rule)
	}
}

func wrappedRows(visualWidth, termWidth int) int {
	if visualWidth <= 0 || termWidth <= 0 {
		return 1
	}
	return max(1, (visualWidth+termWidth-1)/termWidth)
}

// textRows also counts the cell that a wide character leaves empty at the
// right margin.
func textRows(s string, width int) int {
	row, col, escape := 1, 0, false
	for _, r := range s {
		if escape || r == '\x1b' {
			escape = !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z')
			continue
		}
		cells := RuneWidth(r)
		if col > 0 && col+cells > width {
			row, col = row+1, 0
		}
		col += cells
	}
	return row
}

// inputLayout uses the prompt and rule lengths from the frame being measured.
// On resize the terminal has reflowed the old frame, before we draw new rules.
func (s *editState) inputLayout(width int) (cursorRow, cursorCol, endRow int) {
	s.eachPosition(width, func(i, row, col int) {
		if i == s.cursor {
			cursorRow, cursorCol = row, col
		}
		endRow = row
	})
	return cursorRow, cursorCol, endRow
}

// eachPosition visits every place where the cursor can stand.
func (s *editState) eachPosition(width int, visit func(i, row, col int)) {
	row, col := 0, 0
	if s.header != "" {
		row = textRows(s.header, width)
	}
	if s.chrome {
		row += wrappedRows(s.width, width)
	}
	addPrefix := func(cells int) {
		rows := wrappedRows(cells, width)
		row += rows - 1
		col = cells - (rows-1)*width
	}
	addPrefix(s.promptWidth)
	contWidth := VisibleWidth(s.continuation())
	for i, r := range s.buf {
		rw := RuneWidth(r)
		// An exact right-margin fill wraps only on the next visible
		// character. A double-width rune may wrap one cell earlier.
		if r != '\n' && rw > 0 && col > 0 && col+rw > width {
			row++
			col = 0
		}
		visit(i, row, min(col, width-1))
		if i == 0 && s.shell() {
			continue // part of the prompt
		}
		if r == '\n' {
			row++
			addPrefix(contWidth)
		} else {
			col += rw
		}
	}
	visit(len(s.buf), row, min(col, width-1))
}

// moveRow moves the cursor to the closest column of an adjacent displayed row.
// It reports false at the first or last row, where the key means something else.
func (s *editState) moveRow(delta int) bool {
	if s.width <= 0 {
		return false
	}
	row, col, _ := s.inputLayout(s.width)
	target := -1
	s.eachPosition(s.width, func(i, r, c int) {
		if r == row+delta && (target < 0 || c <= col) {
			target = i
		}
	})
	if target < 0 {
		return false
	}
	s.cursor = s.snapOutOfPaste(target, delta)
	return true
}

func (s *editState) cursorRowAtWidth(width int) int {
	row, _, _ := s.inputLayout(width)
	return row
}

func (s *editState) continuation() string {
	if s.width <= VisibleWidth(continuationPrompt) {
		return ""
	}
	return continuationPrompt
}

// render redraws the composer frame, multiline buffer, optional hints/footer,
// and positions the terminal cursor accurately across wrapped lines.
func (s *editState) render(w io.Writer) {
	s.renderFrame(w, false)
}

// leave keeps the input on the screen. The next output starts below its last
// row, wherever the cursor was.
func (s *editState) leave(w io.Writer) {
	s.cursor = len(s.buf)
	s.render(w)
	fmt.Fprint(w, "\r\n")
}

func (s *editState) renderFrame(w io.Writer, cleared bool) {
	var b strings.Builder
	// Return to the first line of the previous render and clear below.
	b.WriteByte('\r')
	if s.cursorRow > 0 {
		fmt.Fprintf(&b, "\033[%dA", s.cursorRow)
	}
	if !cleared {
		b.WriteString("\033[J")
	}

	start := b.Len()
	if s.header != "" {
		b.WriteString(s.header)
		b.WriteString("\r\n")
	}
	if s.chrome {
		s.writeRule(&b)
		b.WriteString("\r\n")
	}

	prompt, plain, text := s.prompt, "> ", s.buf
	if s.shell() {
		prompt, plain, text = s.shellPrompt, "! ", s.buf[1:]
	}
	if VisibleWidth(prompt) >= s.width {
		prompt = truncateWidth(plain, s.width-1)
	}
	s.promptWidth = VisibleWidth(prompt)
	b.WriteString(prompt)
	if len(s.buf) == 0 && s.placeholder != "" {
		ph := truncateWidth(s.placeholder, max(0, s.width-s.promptWidth))
		if ph != "" {
			if s.ansi {
				b.WriteString("\033[2m")
				b.WriteString(ph)
				b.WriteString("\033[0m")
			} else {
				b.WriteString(ph)
			}
		}
	}

	cont := s.continuation()
	for _, r := range text {
		if r == '\n' {
			b.WriteString("\r\n")
			b.WriteString(cont)
		} else if r == '\t' {
			b.WriteByte(' ') // one cell, as in inputLayout
		} else {
			b.WriteRune(r)
		}
	}
	curRow, curCol, endRow := s.inputLayout(s.width)
	if s.chrome {
		b.WriteString("\r\n")
		s.writeRule(&b)
		endRow++
	}
	endRow += s.renderPopup(&b)
	if len(s.hints) > 0 {
		limit := min(len(s.hints), 12)
		line := strings.Join(s.hints[:limit], "  ")
		if len(s.hints) > limit {
			line += fmt.Sprintf("  …(+%d)", len(s.hints)-limit)
		}
		line = truncateWidth(line, s.width)
		b.WriteString("\r\n")
		if s.ansi {
			b.WriteString("\033[2m")
			b.WriteString(line)
			b.WriteString("\033[0m")
		} else {
			b.WriteString(line)
		}
		endRow++
	}
	if s.footer != "" {
		for line := range strings.SplitSeq(s.footer, "\n") {
			b.WriteString("\r\n")
			b.WriteString(line)
			endRow += wrappedRows(VisibleWidth(line), s.width)
		}
	}

	// Move cursor back to (curRow, curCol).
	end := b.Len()
	if up := endRow - curRow; up > 0 {
		fmt.Fprintf(&b, "\033[%dA", up)
	}
	b.WriteByte('\r')
	if curCol > 0 {
		fmt.Fprintf(&b, "\033[%dC", curCol)
	}
	output, visible := b.String(), b.String()[start:end]
	if s.ansi && s.chrome {
		next := editFrame{visible: visible, width: s.width, rows: endRow + 1, cursorRow: curRow, cursorCol: curCol}
		output = next.patch(s.frame, output)
		s.frame = next
	} else {
		s.frame = editFrame{}
	}
	s.cursorRow = curRow
	if v, ok := w.(frameWriter); ok {
		v.WriteFrame(output, visible, curRow, endRow+1)
		return
	}
	if output != "" {
		io.WriteString(w, output)
	}
}

func truncateWidth(s string, maxWidth int) string {
	var b strings.Builder
	w := 0
	for _, r := range s {
		rw := RuneWidth(r)
		if w+rw > maxWidth {
			return b.String()
		}
		b.WriteRune(r)
		w += rw
	}
	return s
}
