package terminal

import (
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/Koki-Taniguchi/hive/internal/lineinput"
)

// Only the running Hive editor requests mouse reports. Normal output stays
// in the terminal scrollback. A drag or wheel gesture freezes a bounded view
// of Hive's own rows until the gesture ends or the user returns to typing.
const (
	mouseOn           = "\033[?1002h\033[?1006h"
	mouseOff          = "\033[?1006l\033[?1002l"
	maxSelectionLines = 2048
	maxSelectionBytes = 1 << 20
)

type selectionScreen struct {
	mu                         sync.Mutex
	out                        io.Writer
	width, height              func() int
	raw                        func() (func(), error)
	copyText                   func(string)
	filter                     selectionFilter
	history                    []string
	originals                  []*original // rows that a translation may still replace
	base, settled              int         // lines before history, and before the last loss of position
	partial, frame, carry      string
	size, cols, rows, frameTop int
	query, located, answered   bool // the terminal confirmed frameTop, or did before
	unsure                     bool // the input box may have more rows than drawn
	mark, queryCursor          int  // the column that identifies the reply
	added, lowest, highest     int  // turn the row in the reply into frameTop
	lost                       time.Time
	resized                    bool // rows may be empty below the input box
	frameRows                  int

	view              []selectionRow
	first, live       int
	anchor, end       screenPoint
	dragging, overlay bool
	painted           []paintedSelection
	held              []selectionWrite
	heldBytes         int
}

type paintedSelection struct {
	index, lo, hi int
}

type selectionWriter struct {
	s   *selectionScreen
	dst io.Writer
}
type selectionWrite struct {
	w    *selectionWriter
	text string
}

func (c *Client) trackSelection() *selectionScreen {
	if !c.ANSI || c.Raw == nil || c.Height == nil || c.CopySelection == nil || c.Height() <= 0 {
		return nil
	}
	s := &selectionScreen{out: c.Out, raw: c.Raw, width: c.width, height: c.Height, copyText: c.CopySelection, cols: c.width(), rows: c.Height()}
	c.Out = &selectionWriter{s, c.Out}
	c.Err = &selectionWriter{s, c.Err}
	return s
}

func (s *selectionScreen) enable() (func(), error) {
	restore, err := s.raw()
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.lose()
	io.WriteString(s.out, mouseOn)
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		s.closeView()
		io.WriteString(s.out, mouseOff)
		s.mu.Unlock()
		restore()
	}, nil
}

func (w *selectionWriter) emit(text string) (int, error) {
	s := w.s
	if s.view != nil {
		if s.heldBytes+len(text) <= maxSelectionBytes {
			s.held = append(s.held, selectionWrite{w, text})
			s.heldBytes += len(text)
			return len(text), nil
		}
		s.closeView()
	}
	return io.WriteString(w.dst, text)
}

func (w *selectionWriter) Write(p []byte) (int, error) {
	s := w.s
	s.mu.Lock()
	defer s.mu.Unlock()
	text := string(p)
	if strings.Contains(text, "\033[2J") {
		s.base += len(s.history)
		s.history, s.partial, s.size = nil, "", 0
		s.filter, s.carry = selectionFilter{}, ""
		s.move(0, 0)
	}
	filtered := s.filter.clean(text, true)
	if filtered != "" {
		if filtered == "\n" && s.frame != "" {
			// The plain editor commits the last visible input with CRLF.
			var f selectionFilter
			s.partial += f.clean(s.frame, true)
		}
		s.frame = ""
		s.record(filtered)
	}
	return w.emit(text)
}

func (s *selectionScreen) record(text string) {
	text = s.partial + text
	for {
		line, rest, ok := strings.Cut(text, "\n")
		if !ok {
			break
		}
		text = rest
		line = s.carry + line
		rows, carry := s.measure(line)
		s.move(rows, s.rows-1)
		s.carry = strings.Clone(carry)
		if len(line) > maxSelectionBytes {
			s.base += len(s.history) + 1
			s.history, s.size = nil, 0
			continue
		}
		s.history = append(s.history, strings.Clone(line))
		s.size += len(line)
		for len(s.history) > maxSelectionLines || s.size > maxSelectionBytes {
			s.size -= len(s.history[0])
			s.history[0] = ""
			s.history = s.history[1:]
			s.base++
		}
	}
	s.partial = strings.Clone(text)
	if len(s.partial) > maxSelectionBytes {
		s.partial = ""
	}
}

func (s *selectionScreen) measure(line string) (rows int, carry string) {
	if len(line) > s.cols || strings.ContainsAny(line, "\033\t") {
		return layoutSelection(nil, line, s.cols)
	}
	return 1, ""
}

func (s *selectionScreen) rowCount(lines []string) (rows int) {
	for _, line := range lines {
		n, _ := s.measure(line)
		rows += n
	}
	return rows
}

// uncertainWidth has the other characters whose width differs between
// RuneWidth, Unicode 17 and the wcwidth of macOS.
var uncertainWidth = &unicode.RangeTable{
	R16: []unicode.Range16{
		{Lo: 0x1160, Hi: 0x11ff, Stride: 1}, {Lo: 0x200d, Hi: 0x200d, Stride: 1},
		{Lo: 0x2028, Hi: 0x2029, Stride: 1}, {Lo: 0x2630, Hi: 0x2637, Stride: 1},
		{Lo: 0x268a, Hi: 0x268f, Stride: 1}, {Lo: 0x3248, Hi: 0x324f, Stride: 1},
		{Lo: 0x4dc0, Hi: 0x4dff, Stride: 1}, {Lo: 0xa960, Hi: 0xa97c, Stride: 1},
		{Lo: 0xfe0f, Hi: 0xfe0f, Stride: 1},
	},
	R32: []unicode.Range32{
		{Lo: 0x16fe0, Hi: 0x1b2fb, Stride: 1}, {Lo: 0x1d300, Hi: 0x1d376, Stride: 1},
		{Lo: 0x1f000, Hi: 0x1faff, Stride: 1},
	},
}

// mayWrap reports a line whose rows depend on the terminal, because terminals
// disagree on the width of some symbols.
func (s *selectionScreen) mayWrap(line string) bool {
	extra := 0
	for _, r := range line {
		if unicode.In(r, unicode.Mc, uncertainWidth) {
			extra++
		}
	}
	return extra > 0 && lineinput.VisibleWidth(line)+extra+7*strings.Count(line, "\t") > s.cols
}

// nextLine numbers the lines of the transcript, including dropped ones.
func (w *selectionWriter) nextLine() int {
	w.s.mu.Lock()
	defer w.s.mu.Unlock()
	return w.s.base + len(w.s.history)
}

// waiting reports that replace has to wait for the user to leave the view, or
// a short time for the position of the input box.
func (w *selectionWriter) waiting() bool {
	w.s.mu.Lock()
	defer w.s.mu.Unlock()
	return w.s.view != nil || w.s.answered && !w.s.located && time.Since(w.s.lost) < 2*time.Second
}

// lose makes the next input box ask for its position.
func (s *selectionScreen) lose() {
	if s.located {
		s.lost = time.Now()
	}
	s.query, s.located = true, false
}

// move follows output that adds rows and scrolls at the last row. The reply to
// an earlier question goes through the same moves.
func (s *selectionScreen) move(rows, last int) {
	s.added += rows
	for _, top := range []*int{&s.frameTop, &s.lowest, &s.highest} {
		*top = min(last, max(0, *top)+rows)
	}
}

// settle gives up on the position of the rows above. The terminal reflows
// them after a resize, and echoes typed answers that are not recorded here.
func (s *selectionScreen) settle() { s.settled = s.base + len(s.history) }

// replace changes finished lines, and returns how far the later ones moved.
// The scroll view shows the change even when the rows have left the screen. The
// caller holds the lock.
func (w *selectionWriter) replace(first, end int, text string) (moved int) {
	s := w.s
	if first < s.base || text == "" {
		return 0
	}
	lo, hi := first-s.base, end-s.base
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	moved = len(lines) - (hi - lo)
	if !w.repaint(lo, hi, lines) {
		// The rows on the screen may no longer match the history up to here.
		s.settled = max(s.settled, end) + moved
	}
	for _, line := range s.history[lo:hi] {
		s.size -= len(line)
	}
	for _, line := range lines {
		s.size += len(line)
	}
	s.history = slices.Replace(s.history, lo, hi, lines...)
	return moved
}

// repaint shows lines in place of history[lo:hi] while some of those rows are
// on the screen. The cursor is below the transcript, where no form is drawn.
// The rows below only shift, because the history does not keep their links.
func (w *selectionWriter) repaint(lo, hi int, lines []string) bool {
	s := w.s
	if s.view != nil || !s.located || s.width() != s.cols || s.height() != s.rows || s.base+lo < s.settled || s.partial != "" ||
		slices.ContainsFunc(s.history[lo:], s.mayWrap) || slices.ContainsFunc(lines, s.mayWrap) || s.rowCount(lines) != len(lines) {
		return false
	}
	below := s.rowCount(s.history[hi:])
	old := min(s.rowCount(s.history[lo:hi]), s.frameTop-below)
	if old <= 0 {
		return false
	}
	// Only the end of a long text fits.
	lines = lines[max(0, len(lines)-(s.rows-1-below)):]
	rows := len(lines)
	var b strings.Builder
	b.WriteString(ansiReset + "\r")
	if more := rows - old; more > 0 {
		// Scroll first when the rows below would not fit.
		fmt.Fprintf(&b, "%s\033[%dA", strings.Repeat("\n", more), more)
	}
	fmt.Fprintf(&b, "\033[%dA\033[%dM\033[%dL", below+old, old, rows)
	for _, line := range lines {
		b.WriteString(line + "\r\n")
	}
	if below > 0 {
		fmt.Fprintf(&b, "\033[%dB", below)
	}
	b.WriteString(s.carry)
	_, _ = w.emit(b.String())
	s.move(rows-old, s.rows-1)
	return true
}

// place remembers the lines that write adds.
func (w *selectionWriter) place(at *original, write func()) {
	first := w.nextLine()
	write()
	end := w.nextLine()
	w.s.mu.Lock()
	defer w.s.mu.Unlock()
	at.first, at.end = first, end
	w.s.originals = append(w.s.originals, at)
}

// translate puts a translation in the place of its original, and moves the
// ones below it. No form is drawn.
func (w *selectionWriter) translate(p passage) {
	s := w.s
	s.mu.Lock()
	defer s.mu.Unlock()
	first, end := p.from.first, p.to.end
	moved := w.replace(first, end, p.from.render(p.text))
	s.originals = slices.DeleteFunc(s.originals, func(at *original) bool {
		if at.first >= end {
			at.first += moved
			at.end += moved
			return false
		}
		return at.first >= first || at.first < s.base
	})
}

// WriteFrame receives the editor's visible text separately from cursor moves.
// Query the terminal after the first frame and after a resize, so shell output
// above Hive never becomes part of a selection.
func (w *selectionWriter) WriteFrame(output, visible string, cursor, frameRows int) {
	w.s.mu.Lock()
	defer w.s.mu.Unlock()
	w.frame(output, visible, cursor, frameRows, true)
}

// Resized also covers a window that is back at its old size, where the input box
// may have moved in between.
func (w *selectionWriter) Resized() {
	w.s.mu.Lock()
	defer w.s.mu.Unlock()
	w.s.lose()
	w.s.settle()
	w.s.resized = true
}

func (w *selectionWriter) frame(output, visible string, cursor, frameRows int, ask bool) {
	s := w.s
	cols, rows := s.width(), max(1, s.height())
	if cols != s.cols || rows != s.rows {
		s.closeView()
		s.cols, s.rows, s.resized = cols, rows, true
		s.lose()
		s.settle()
	}
	s.frame = visible
	if visible != "" {
		s.move(0, rows-frameRows)
		s.frameRows = frameRows
		unsure := slices.ContainsFunc(strings.Split(visible, "\n"), s.mayWrap)
		if unsure {
			s.settle()
		} else if s.unsure {
			s.lose()
		}
		s.unsure = unsure
		if s.query && ask {
			// The column tells this reply from a late one.
			s.mark = (s.mark + 1) % cols
			output += fmt.Sprintf("\0337\033[%dG\033[6n\0338", s.mark+1)
			s.query, s.queryCursor = false, cursor
			s.added, s.lowest, s.highest = 0, math.MinInt32, math.MaxInt32
		}
	}
	if output != "" {
		_, _ = w.emit(output)
	}
}

// fill moves the input box down to the last row after a resize. In a taller
// window, terminals such as Ghostty bring rows back from the scrollback only
// when the cursor is on the last row, and otherwise add empty ones below. A
// narrower one leaves the space of the wrapped input box. The scrollback keeps
// its own copy of the rows that are shown again.
func (s *selectionScreen) fill() {
	if !s.resized || s.unsure || s.view != nil || s.frame == "" || s.height() != s.rows {
		return
	}
	s.resized = false
	var rows []selectionRow
	for _, line := range s.history {
		rows = wrapSelection(rows, line, s.cols)
	}
	hidden := max(0, len(rows)-s.frameTop)
	n := min(hidden, max(0, s.rows-s.frameTop-s.frameRows))
	if n == 0 {
		return
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s\0337%s\033[H\033[%dL", syncStart, ansiReset, n)
	// The terminal wraps long lines itself, so that it can join them again.
	// One that reaches the rows already on the screen is written to its end.
	wraps := false
	for i, row := range rows[hidden-n:] {
		if i >= n && !wraps {
			break
		}
		if !wraps {
			fmt.Fprintf(&b, "\033[%d;1H", i+1)
		}
		row.paint(&b, 0, 0)
		wraps = row.soft && !s.mayWrap(row.text)
	}
	fmt.Fprintf(&b, "\0338\033[%dB%s", n, syncEnd)
	io.WriteString(s.out, b.String())
	s.move(n, s.rows-1)
}

func (s *selectionScreen) snapshot() {
	if s.view != nil {
		return
	}
	for _, line := range s.history {
		s.view = wrapSelection(s.view, line, s.cols)
	}
	s.live = len(s.view) - s.frameTop
	s.first = s.live
	var f selectionFilter
	carry := s.carry
	for line := range strings.SplitSeq(f.clean(s.frame, true), "\n") {
		_, carry = layoutSelection(&s.view, carry+line, s.cols)
	}
}

func (s *selectionScreen) closeView() {
	if s.overlay {
		io.WriteString(s.out, "\033[0m\033[?1049l\033[?25h")
	}
	s.view = nil
	s.painted = nil
	s.dragging, s.overlay = false, false
	for _, v := range s.held {
		io.WriteString(v.w.dst, v.text)
	}
	s.held, s.heldBytes = nil, 0
}

func (s *selectionScreen) handle(k lineinput.Key) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if k.Kind == lineinput.KeyPosition {
		if k.X == s.mark && k.Y < s.rows && !s.located && !s.query {
			s.frameTop = min(max(k.Y-s.queryCursor+s.added, s.lowest), s.highest)
			s.located, s.answered = true, true
			s.fill()
		}
		return true
	}
	if k.Kind != lineinput.KeyMouse {
		dismiss := s.view != nil && k.Kind == lineinput.KeyEscape
		s.closeView()
		return dismiss
	}
	if k.X >= s.cols || k.Y >= s.rows {
		return true
	}
	switch k.Button {
	case 64, 65:
		if s.dragging {
			return true
		}
		s.snapshot()
		if k.Button == 64 {
			s.first = max(0, s.first-3)
		} else {
			s.first += 3
		}
		if s.first >= s.live {
			s.closeView()
		} else {
			s.paint()
		}
	case 0, 32:
		if k.Release {
			if !s.dragging {
				return true
			}
			s.end = screenPoint{k.X, s.first + k.Y}
			text := selectedText(s.view, s.cols, s.anchor, s.end)
			s.dragging = false
			if s.first == s.live {
				s.closeView()
			} else {
				s.paint()
			}
			if strings.TrimSpace(text) != "" {
				s.copyText(text)
			}
		} else if k.Button == 0 {
			s.snapshot()
			s.dragging = true
			s.anchor = screenPoint{k.X, s.first + k.Y}
			s.end = s.anchor
		} else if s.dragging {
			next := screenPoint{k.X, s.first + k.Y}
			if next != s.end {
				s.end = next
				s.paint()
			}
		}
	}
	return true
}

func (s *selectionScreen) paint() {
	var b strings.Builder
	b.WriteString(syncStart)
	if !s.overlay {
		b.WriteString("\033[?1049h\033[?25l")
		s.overlay = true
	}
	// The snapshot is immutable. During a drag only the highlighted
	// portions of the affected rows need to be redrawn.
	changed := false
	for y := max(0, s.first); y < min(len(s.view), s.first+s.rows); y++ {
		row := s.view[y]
		lo, hi := 0, 0
		if s.dragging {
			lo, hi = selectionSpan(row, y, s.cols, s.anchor, s.end)
		}
		i := y - s.first
		key := paintedSelection{y + 1, lo, hi}
		if i < len(s.painted) && s.painted[i] == key {
			continue
		}
		for len(s.painted) <= i {
			s.painted = append(s.painted, paintedSelection{})
		}
		s.painted[i] = key
		if !changed {
			b.WriteString(ansiReset)
			changed = true
		}
		fmt.Fprintf(&b, "\033[%d;1H", i+1)
		row.paint(&b, lo, hi)
		if lineinput.VisibleWidth(row.text) < s.cols {
			b.WriteString("\033[K")
		}
	}
	if !changed {
		return
	}
	b.WriteString(syncEnd)
	io.WriteString(s.out, b.String())
}
