package lineinput

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxHistory         = 200
	continuationPrompt = "  │ "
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
	Reader      *Reader
	Out         io.Writer
	Raw         func() (func(), error)
	Width       func() int
	Complete    func(prefix string) Completion
	Popup       func(prefix string) Popup
	OnBackTab   func() (prompt string)
	OnCtrlC     func(empty bool) (quit bool)
	Echo        func(text string) string
	Placeholder string
	Footer      func(width int) string
	Chrome      bool
	ANSI        bool

	history []string
}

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
	return NewKeyDecoder(e.Reader.in)
}

// Edit displays prompt and reads one submission. When Raw is unavailable or
// fails, it falls back cleanly to cooked-mode ReadLine.
func (e *Editor) Edit(ctx context.Context, prompt string) (string, error) {
	return e.EditWithInitial(ctx, prompt, "")
}

// EditWithInitial displays prompt pre-populated with initial text when raw
// mode is active.
func (e *Editor) EditWithInitial(ctx context.Context, prompt, initial string) (string, error) {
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

	dec := NewKeyDecoder(e.Reader.in)
	st := editState{
		prompt:      prompt,
		promptWidth: VisibleWidth(prompt),
		width:       e.termWidth(),
		histIdx:     len(e.history),
		ansi:        e.ANSI,
		chrome:      e.Chrome,
		placeholder: e.Placeholder,
		footer:      e.footerText(e.termWidth()),
	}
	if initial != "" {
		st.setText(initial)
	}
	st.render(e.Out)

	for {
		k, err := dec.Next(ctx)
		if err != nil {
			fmt.Fprint(e.Out, "\r\n")
			return "", err
		}
		if st.pasting {
			switch k.Kind {
			case KeyPasteEnd:
				st.pasting = false
				e.syncWidth(&st)
				st.commitPaste()
				st.popupDismissed = false
				e.refreshPopup(&st)
				st.render(e.Out)
			case KeyEnter, KeyAltEnter:
				st.pasteBuf = append(st.pasteBuf, '\n')
			case KeyTab:
				st.pasteBuf = append(st.pasteBuf, '\t')
			case KeyRune:
				st.pasteBuf = append(st.pasteBuf, k.Rune)
			}
			continue
		}
		e.syncWidth(&st)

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
				st.render(e.Out)
			case KeyEnter, KeyTab:
				st.acceptPopup(false)
				e.refreshPopup(&st)
				st.render(e.Out)
			case KeyUp, KeyCtrlP, KeyCtrlR:
				if len(st.popup.Items) > 0 {
					st.popupIdx = (st.popupIdx + 1) % len(st.popup.Items)
					st.render(e.Out)
				}
			case KeyDown, KeyCtrlN:
				if len(st.popup.Items) > 0 {
					st.popupIdx = (st.popupIdx - 1 + len(st.popup.Items)) % len(st.popup.Items)
					st.render(e.Out)
				}
			case KeyBackspace:
				if len(st.histQuery) > 0 {
					st.histQuery = st.histQuery[:len(st.histQuery)-1]
					e.refreshPopup(&st)
					st.render(e.Out)
				}
			case KeyCtrlU:
				st.histQuery = nil
				e.refreshPopup(&st)
				st.render(e.Out)
			case KeyRune:
				st.histQuery = append(st.histQuery, k.Rune)
				e.refreshPopup(&st)
				st.render(e.Out)
			}
			continue
		}

		switch k.Kind {
		case KeyPasteStart:
			st.pasting = true
		case KeyEscape:
			if len(st.popup.Items) > 0 {
				st.popupDismissed = true
				st.popup = Popup{}
				st.popupIdx = 0
				st.render(e.Out)
			}
		case KeyCtrlR:
			st.histSearch = true
			st.histQuery = nil
			st.popupIdx = 0
			e.refreshPopup(&st)
			st.render(e.Out)
		case KeyEnter:
			if len(st.popup.Items) > 0 {
				submitNow := st.acceptPopup(true)
				if !submitNow {
					e.refreshPopup(&st)
					st.render(e.Out)
					continue
				}
			}
			if st.endsWithBackslash() {
				st.buf = append(st.buf[:st.cursor-1], st.buf[st.cursor:]...)
				st.cursor--
				st.insertRune('\n')
				st.popupDismissed = false
				e.refreshPopup(&st)
				st.render(e.Out)
				continue
			}
			st.hints = nil
			st.popup = Popup{}
			if e.Echo != nil && len(st.buf) > 0 {
				st.clear(e.Out)
				fmt.Fprint(e.Out, strings.ReplaceAll(e.Echo(string(st.buf)), "\n", "\r\n"))
				return st.expandPastes(), nil
			}
			st.chrome = false
			st.footer = ""
			st.placeholder = ""
			st.render(e.Out)
			fmt.Fprint(e.Out, "\r\n")
			return st.expandPastes(), nil
		case KeyAltEnter:
			st.insertRune('\n')
			st.popupDismissed = false
			e.refreshPopup(&st)
			st.render(e.Out)
		case KeyRune:
			st.insertRune(k.Rune)
			st.popupDismissed = false
			e.refreshPopup(&st)
			st.render(e.Out)
		case KeyBackspace:
			if st.cursor > 0 {
				st.buf = append(st.buf[:st.cursor-1], st.buf[st.cursor:]...)
				st.cursor--
				st.popupDismissed = false
				e.refreshPopup(&st)
				st.render(e.Out)
			}
		case KeyDelete:
			if st.cursor < len(st.buf) {
				st.buf = append(st.buf[:st.cursor], st.buf[st.cursor+1:]...)
				st.popupDismissed = false
				e.refreshPopup(&st)
				st.render(e.Out)
			}
		case KeyCtrlD:
			if len(st.buf) == 0 {
				st.clear(e.Out)
				return "", io.EOF
			}
			if st.cursor < len(st.buf) {
				st.buf = append(st.buf[:st.cursor], st.buf[st.cursor+1:]...)
				st.popupDismissed = false
				e.refreshPopup(&st)
				st.render(e.Out)
			}
		case KeyCtrlC:
			st.hints = nil
			st.popup = Popup{}
			empty := len(st.buf) == 0
			if e.OnCtrlC != nil {
				if e.OnCtrlC(empty) {
					st.clear(e.Out)
					return "", io.EOF
				}
				st.buf = nil
				st.cursor = 0
				st.clear(e.Out)
				if !empty {
					fmt.Fprint(e.Out, "^C\r\n")
				}
				return "", nil
			}
			if empty {
				st.clear(e.Out)
				fmt.Fprint(e.Out, "Type /exit or press Ctrl+D to quit\r\n")
				return "", nil
			}
			st.buf = nil
			st.cursor = 0
			st.clear(e.Out)
			fmt.Fprint(e.Out, "^C\r\n")
			return "", nil
		case KeyLeft, KeyCtrlB:
			if st.cursor > 0 {
				st.cursor--
				e.refreshPopup(&st)
				st.render(e.Out)
			}
		case KeyRight, KeyCtrlF:
			if st.cursor < len(st.buf) {
				st.cursor++
				e.refreshPopup(&st)
				st.render(e.Out)
			}
		case KeyHome, KeyCtrlA:
			st.cursor = st.lineStart()
			e.refreshPopup(&st)
			st.render(e.Out)
		case KeyEnd, KeyCtrlE:
			st.cursor = st.lineEnd()
			e.refreshPopup(&st)
			st.render(e.Out)
		case KeyWordLeft:
			st.cursor = st.prevWord()
			e.refreshPopup(&st)
			st.render(e.Out)
		case KeyWordRight:
			st.cursor = st.nextWord()
			e.refreshPopup(&st)
			st.render(e.Out)
		case KeyCtrlW:
			target := st.prevWord()
			if target < st.cursor {
				st.buf = append(st.buf[:target], st.buf[st.cursor:]...)
				st.cursor = target
				st.popupDismissed = false
				e.refreshPopup(&st)
				st.render(e.Out)
			}
		case KeyCtrlU:
			start := st.lineStart()
			if start < st.cursor {
				st.buf = append(st.buf[:start], st.buf[st.cursor:]...)
				st.cursor = start
				st.popupDismissed = false
				e.refreshPopup(&st)
				st.render(e.Out)
			}
		case KeyCtrlK:
			end := st.lineEnd()
			if st.cursor < end {
				st.buf = append(st.buf[:st.cursor], st.buf[end:]...)
				st.popupDismissed = false
				e.refreshPopup(&st)
				st.render(e.Out)
			}
		case KeyCtrlL:
			if e.ANSI {
				fmt.Fprint(e.Out, "\033[2J\033[H")
			}
			st.cursorRow = 0
			st.render(e.Out)
		case KeyUp, KeyCtrlP:
			if len(st.popup.Items) > 0 {
				st.popupIdx = (st.popupIdx - 1 + len(st.popup.Items)) % len(st.popup.Items)
				st.render(e.Out)
				continue
			}
			if len(e.history) > 0 && st.histIdx > 0 {
				if st.histIdx == len(e.history) {
					st.draft = string(st.buf)
				}
				st.histIdx--
				st.setText(e.history[st.histIdx])
				st.popupDismissed = true
				st.popup = Popup{}
				st.render(e.Out)
			}
		case KeyDown, KeyCtrlN:
			if len(st.popup.Items) > 0 {
				st.popupIdx = (st.popupIdx + 1) % len(st.popup.Items)
				st.render(e.Out)
				continue
			}
			if st.histIdx < len(e.history) {
				st.histIdx++
				if st.histIdx == len(e.history) {
					st.setText(st.draft)
				} else {
					st.setText(e.history[st.histIdx])
				}
				st.popupDismissed = true
				st.popup = Popup{}
				st.render(e.Out)
			}
		case KeyTab:
			if len(st.popup.Items) > 0 {
				st.acceptPopup(false)
				e.refreshPopup(&st)
				st.render(e.Out)
				continue
			}
			e.applyCompletion(&st)
			st.render(e.Out)
		case KeyBackTab:
			if e.OnBackTab != nil {
				if nextPrompt := e.OnBackTab(); nextPrompt != "" {
					st.prompt = nextPrompt
					st.promptWidth = VisibleWidth(nextPrompt)
				}
				st.footer = e.footerText(st.width)
				e.refreshPopup(&st)
				st.render(e.Out)
			}
		}
	}
}

func (e *Editor) footerText(width int) string {
	if e.Footer == nil {
		return ""
	}
	return e.Footer(width)
}

func (e *Editor) termWidth() int {
	if e.Width != nil {
		if w := e.Width(); w >= 20 {
			return w
		}
	}
	return 80
}

// syncWidth detects terminal/pane resizes between keystrokes, recalculates how
// many rows above the cursor the previous render now occupies after terminal
// reflow, and updates width and footer before the next clear/render.
func (e *Editor) syncWidth(st *editState) {
	w := e.termWidth()
	if w == st.width {
		return
	}
	st.cursorRow = st.cursorRowAtWidth(w)
	st.width = w
	st.footer = e.footerText(w)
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
	prompt         string
	promptWidth    int
	width          int
	buf            []rune
	cursor         int
	histIdx        int
	draft          string
	pasting        bool
	pasteBuf       []rune
	pasteSeq       int
	pastes         []pasteBlock
	ansi           bool
	chrome         bool
	placeholder    string
	footer         string
	hints          []string
	popup          Popup
	popupIdx       int
	popupDismissed bool
	histSearch     bool
	histQuery      []rune
	cursorRow      int
}

func (s *editState) byteLen() int {
	n := 0
	for _, r := range s.buf {
		n += utf8.RuneLen(r)
	}
	return n
}

func (s *editState) insertRune(r rune) {
	if s.byteLen()+utf8.RuneLen(r) > MaxBytes {
		return
	}
	s.buf = append(s.buf, 0)
	copy(s.buf[s.cursor+1:], s.buf[s.cursor:])
	s.buf[s.cursor] = r
	s.cursor++
}

func (s *editState) setText(text string) {
	s.buf = []rune(text)
	s.cursor = len(s.buf)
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
	s.buf = next
	s.cursor = start + len(rep)
}

func (s *editState) endsWithBackslash() bool {
	return s.cursor > 0 && s.cursor == len(s.buf) && s.buf[s.cursor-1] == '\\'
}

func (s *editState) lineStart() int {
	i := s.cursor
	for i > 0 && s.buf[i-1] != '\n' {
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
	for i > 0 && unicode.IsSpace(s.buf[i-1]) {
		i--
	}
	for i > 0 && !unicode.IsSpace(s.buf[i-1]) {
		i--
	}
	return i
}

func (s *editState) nextWord() int {
	i := s.cursor
	for i < len(s.buf) && !unicode.IsSpace(s.buf[i]) {
		i++
	}
	for i < len(s.buf) && unicode.IsSpace(s.buf[i]) {
		i++
	}
	return i
}

func (s *editState) clear(w io.Writer) {
	var b strings.Builder
	b.WriteByte('\r')
	if s.cursorRow > 0 {
		fmt.Fprintf(&b, "\033[%dA", s.cursorRow)
	}
	b.WriteString("\033[J")
	s.cursorRow = 0
	fmt.Fprint(w, b.String())
}

func (s *editState) writeRule(b *strings.Builder) {
	rule := strings.Repeat("─", s.width)
	if s.ansi {
		b.WriteString("\033[2m")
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

// cursorRowAtWidth estimates the visual row of the cursor in the previously
// rendered frame after the terminal has been resized from s.width to newWidth.
func (s *editState) cursorRowAtWidth(newWidth int) int {
	row := 0
	if s.chrome {
		row = wrappedRows(s.width, newWidth)
	}
	col := s.promptWidth
	if col >= newWidth {
		row += col / newWidth
		col %= newWidth
	}
	contWidth := VisibleWidth(continuationPrompt)
	pendingWrap := false
	limit := min(s.cursor, len(s.buf))
	for _, r := range s.buf[:limit] {
		if r == '\n' {
			row++
			col = contWidth
			pendingWrap = false
			continue
		}
		rw := RuneWidth(r)
		if pendingWrap {
			row++
			col = 0
			pendingWrap = false
		}
		if col+rw > newWidth {
			row++
			col = 0
		}
		col += rw
		if col == newWidth {
			pendingWrap = true
		}
	}
	if pendingWrap && limit < len(s.buf) && s.buf[limit] != '\n' {
		row++
	}
	return row
}

// render redraws the composer frame, multiline buffer, optional hints/footer,
// and positions the terminal cursor accurately across wrapped lines.
func (s *editState) render(w io.Writer) {
	var b strings.Builder
	// Return to the first line of the previous render and clear below.
	b.WriteByte('\r')
	if s.cursorRow > 0 {
		fmt.Fprintf(&b, "\033[%dA", s.cursorRow)
	}
	b.WriteString("\033[J")

	row, col := 0, s.promptWidth
	if s.chrome {
		s.writeRule(&b)
		b.WriteString("\r\n")
		row = 1
	}

	// Render prompt + buffer lines, tracking visual row/col of cursor and end.
	b.WriteString(s.prompt)
	contWidth := VisibleWidth(continuationPrompt)
	curRow, curCol := row, s.promptWidth
	cursorSet := false

	if len(s.buf) == 0 && s.placeholder != "" {
		cursorSet = true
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

	pendingWrap := false
	for i, r := range s.buf {
		if i == s.cursor {
			if pendingWrap && r != '\n' {
				curRow, curCol, cursorSet = row+1, 0, true
			} else {
				curRow, curCol, cursorSet = row, min(col, max(0, s.width-1)), true
			}
		}
		if r == '\n' {
			b.WriteString("\r\n")
			b.WriteString(continuationPrompt)
			row++
			col = contWidth
			pendingWrap = false
			continue
		}
		rw := RuneWidth(r)
		if pendingWrap {
			row++
			col = 0
			pendingWrap = false
		}
		if col+rw > s.width {
			row++
			col = 0
		}
		b.WriteRune(r)
		col += rw
		if col == s.width {
			pendingWrap = true
		}
	}
	if !cursorSet {
		curRow, curCol = row, min(col, max(0, s.width-1))
	}

	endRow := row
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
		b.WriteString("\r\n")
		if s.ansi {
			b.WriteString("\033[2m")
			b.WriteString(line)
			b.WriteString("\033[0m")
		} else {
			b.WriteString(line)
		}
		endRow += wrappedRows(VisibleWidth(line), s.width)
	}
	if s.footer != "" {
		for line := range strings.SplitSeq(s.footer, "\n") {
			b.WriteString("\r\n")
			b.WriteString(line)
			endRow += wrappedRows(VisibleWidth(line), s.width)
		}
	}

	// Move cursor back to (curRow, curCol).
	if up := endRow - curRow; up > 0 {
		fmt.Fprintf(&b, "\033[%dA", up)
	}
	b.WriteByte('\r')
	if curCol > 0 {
		fmt.Fprintf(&b, "\033[%dC", curCol)
	}
	s.cursorRow = curRow
	fmt.Fprint(w, b.String())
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
