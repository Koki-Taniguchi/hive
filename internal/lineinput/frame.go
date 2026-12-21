package lineinput

import (
	"fmt"
	"strings"
)

// Keep the previous visible frame separate from the terminal instructions.
// Unchanged lines, especially the full-width rules around the prompt, can
// stay in place while the status or the input line changes.
type editFrame struct {
	visible                           string
	width, rows, cursorRow, cursorCol int
}

func (f editFrame) patch(old editFrame, full string) string {
	if old.width != f.width || old.rows != f.rows {
		return full
	}
	if f == old {
		return ""
	}
	if f.width <= 0 || f.rows <= 0 {
		return full
	}
	var b strings.Builder
	at := old.cursorRow
	move := func(row int) {
		b.WriteByte('\r')
		if row > at {
			fmt.Fprintf(&b, "\033[%dB", row-at)
		} else if row < at {
			fmt.Fprintf(&b, "\033[%dA", at-row)
		}
		at = row
	}
	// Work upwards so that a long, soft-wrapped draft above the footer
	// doesn't force a full repaint when only the spinner changes.
	before, after := old.visible, f.visible
	for row := f.rows - 1; before != after; row-- {
		// Bound work for very long multi-line drafts. A status update
		// normally needs just the last two rows.
		if f.rows-row > 32 {
			return full
		}
		a, z := strings.LastIndex(before, "\r\n"), strings.LastIndex(after, "\r\n")
		if (a < 0) != (z < 0) || row < 0 {
			return full
		}
		var prev, next string
		if a < 0 {
			prev, next = before, after
			before, after = "", ""
		} else {
			prev, next = before[a+2:], after[z+2:]
			before, after = before[:a], after[:z]
		}
		// Use the full reflow path for wrapped rows. Cell counts alone
		// cannot predict where a wide character at a margin will wrap.
		cells := VisibleWidth(next)
		if cells > f.width || VisibleWidth(prev) > f.width || strings.ContainsAny(next, "\t") || strings.ContainsAny(prev, "\t") {
			return full
		}
		if prev != next {
			move(row)
			b.WriteString(next)
			// Erasing at the exact right margin would remove the last cell.
			if cells < f.width {
				b.WriteString("\033[K")
			}
		}
	}
	move(f.cursorRow)
	if f.cursorCol > 0 {
		fmt.Fprintf(&b, "\033[%dC", f.cursorCol)
	}
	return b.String()
}
