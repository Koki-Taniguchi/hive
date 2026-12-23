package terminal

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/lineinput"
)

// rawMenu owns the transient rows of a picker or approval prompt. Its cursor
// stays at the end of the last row, unlike the cursor inside the composer.
type rawMenu struct {
	*lineinput.KeyDecoder
	out       io.Writer
	width     func() int
	rows      func(int) []string
	cols      int
	rowWidths []int
}

func (c Client) showMenu(in *lineinput.Reader, out io.Writer, rows func(int) []string) *rawMenu {
	m := &rawMenu{
		KeyDecoder: (&lineinput.Editor{Reader: in}).KeyDecoder(),
		out:        out,
		width:      c.width,
		rows:       rows,
	}
	m.Resize = c.Resize
	m.OnResize = func() {
		if cols := m.width(); cols != m.cols {
			m.draw(cols)
		}
	}
	m.render()
	return m
}

func (m *rawMenu) render() { m.draw(m.width()) }

// Next leaves the replies of the terminal to the screen that asked.
func (m *rawMenu) Next(ctx context.Context) (lineinput.Key, error) {
	for {
		k, err := m.KeyDecoder.Next(ctx)
		w, ok := m.out.(*selectionWriter)
		if err != nil || k.Kind != lineinput.KeyPosition || !ok {
			return k, err
		}
		w.s.handle(k)
	}
}

func (m *rawMenu) clear() { m.write(m.erase(m.width()), "", 0) }

// write keeps the transient rows out of the recorded transcript. It leaves the
// question for the position to the input box, because a typed answer may follow.
func (m *rawMenu) write(output, visible string, rows int) {
	if w, ok := m.out.(*selectionWriter); ok {
		w.s.mu.Lock()
		defer w.s.mu.Unlock()
		w.frame(output, visible, rows-1, rows, false)
		return
	}
	fmt.Fprint(m.out, output)
}

func (m *rawMenu) erase(cols int) string {
	// After a shrink, even old, explicitly separated rows can each have
	// reflowed to multiple terminal rows.
	var lines int
	for _, w := range m.rowWidths {
		lines += max(1, (w+cols-1)/cols)
	}
	if lines > 1 {
		return fmt.Sprintf("\r\033[%dA\033[J", lines-1)
	}
	return "\r\033[J"
}

func (m *rawMenu) draw(cols int) {
	var b strings.Builder
	b.WriteString(m.erase(cols))
	start := b.Len()
	m.cols = cols
	m.rowWidths = m.rowWidths[:0]
	// Leave a cell for terminals that wrap immediately at the right edge.
	limit := max(1, cols-1)
	for i, row := range m.rows(limit) {
		if i != 0 {
			b.WriteString("\r\n")
		}
		line := truncateANSI(row, limit)
		b.WriteString(line)
		m.rowWidths = append(m.rowWidths, lineinput.VisibleWidth(line))
	}
	m.write(b.String(), b.String()[start:], len(m.rowWidths))
}
