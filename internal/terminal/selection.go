package terminal

import (
	"fmt"
	"io"
	"strings"
	"sync"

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
	partial, frame, carry      string
	size, cols, rows, frameTop int
	query, awaiting            bool
	queryCursor                int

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
	s.query = true
	io.WriteString(s.out, mouseOn)
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		s.closeView()
		s.awaiting = false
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
		s.history, s.partial, s.size, s.frameTop = nil, "", 0, 0
		s.filter, s.carry = selectionFilter{}, ""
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
		rows, carry := 1, ""
		if len(line) > s.cols || strings.ContainsAny(line, "\033\t") {
			rows, carry = layoutSelection(nil, line, s.cols)
		}
		s.frameTop = min(s.rows-1, s.frameTop+rows)
		s.carry = strings.Clone(carry)
		if len(line) > maxSelectionBytes {
			s.history, s.size = nil, 0
			continue
		}
		s.history = append(s.history, strings.Clone(line))
		s.size += len(line)
		for len(s.history) > maxSelectionLines || s.size > maxSelectionBytes {
			s.size -= len(s.history[0])
			s.history[0] = ""
			s.history = s.history[1:]
		}
	}
	s.partial = strings.Clone(text)
	if len(s.partial) > maxSelectionBytes {
		s.partial = ""
	}
}

// WriteFrame receives the editor's visible text separately from cursor moves.
// Query the terminal after the first frame and after a resize, so shell output
// above Hive never becomes part of a selection.
func (w *selectionWriter) WriteFrame(output, visible string, cursor, frameRows int) {
	s := w.s
	s.mu.Lock()
	defer s.mu.Unlock()
	cols, rows := s.width(), max(1, s.height())
	if cols != s.cols || rows != s.rows {
		s.closeView()
		s.cols, s.rows, s.query = cols, rows, true
	}
	s.frame = visible
	if visible != "" {
		s.frameTop = min(s.frameTop, rows-frameRows)
		if s.query {
			output += "\033[6n"
			s.query, s.awaiting, s.queryCursor = false, true, cursor
		}
	}
	if output != "" {
		_, _ = w.emit(output)
	}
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
		if s.awaiting && k.Y < s.rows && k.X < s.cols {
			s.frameTop = k.Y - s.queryCursor
			s.awaiting = false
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
