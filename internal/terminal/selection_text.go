package terminal

import (
	"strings"
	"unicode"

	"github.com/Koki-Taniguchi/hive/internal/lineinput"
)

// selectionRow is one terminal row. Soft wraps must not become newlines on
// the clipboard. Column offsets count cells, not bytes or Unicode code points.
type selectionRow struct {
	text string
	soft bool
}

type screenPoint struct{ x, y int }

// Both the transcript and the input frame contain styling and window titles.
// Only printable text may be replayed by the selection view or copied.
func plainSelection(s string) string {
	const (
		text = iota
		esc
		csi
		osc
		oscEsc
	)
	state := text
	var b strings.Builder
	for _, r := range s {
		switch state {
		case text:
			switch {
			case r == '\033':
				state = esc
			case r == '\n' || r == '\t' || !unicode.IsControl(r) && !unicode.Is(unicode.Bidi_Control, r):
				b.WriteRune(r)
			}
		case esc:
			switch r {
			case '[':
				state = csi
			case ']':
				state = osc
			default:
				state = text
			}
		case csi:
			if r >= 0x40 && r <= 0x7e {
				state = text
			}
		case osc:
			if r == '\a' {
				state = text
			} else if r == '\033' {
				state = oscEsc
			}
		case oscEsc:
			if r == '\\' {
				state = text
			} else {
				state = osc
			}
		}
	}
	return b.String()
}

func wrapSelection(dst []selectionRow, line string, width int) []selectionRow {
	row := selectionRow{}
	var b strings.Builder
	col := 0
	for _, r := range line {
		w := lineinput.RuneWidth(r)
		if r == '\t' {
			spaces := min(8-col%8, max(0, width-1-col))
			b.WriteString(strings.Repeat(" ", spaces))
			col += spaces
			continue
		}
		if col > 0 && w > 0 && col+w > width {
			row.text, row.soft = b.String(), true
			dst = append(dst, row)
			b.Reset()
			col = 0
		}
		b.WriteRune(r)
		col += w
	}
	return append(dst, selectionRow{text: b.String()})
}

// cellSpan expands endpoints inside a wide glyph to the complete glyph and
// includes its combining marks.
func cellSpan(line string, left, right int) (int, int) {
	lo, hi, col := len(line), len(line), 0
	for i, r := range line {
		w := lineinput.RuneWidth(r)
		if w == 0 {
			continue
		}
		if col > right {
			hi = i
			break
		}
		if col+w > left && lo == len(line) {
			lo = i
		}
		col += w
	}
	return min(lo, hi), hi
}

func selectionSpan(row selectionRow, y, width int, a, b screenPoint) (int, int) {
	if a.y > b.y || a.y == b.y && a.x > b.x {
		a, b = b, a
	}
	if y < a.y || y > b.y {
		return 0, 0
	}
	left, right := 0, width-1
	if y == a.y {
		left = a.x
	}
	if y == b.y {
		right = b.x
	}
	return cellSpan(row.text, left, right)
}

func selectedText(rows []selectionRow, width int, a, b screenPoint) string {
	if a == b {
		return ""
	}
	var out strings.Builder
	end := min(len(rows)-1, max(a.y, b.y))
	for y := max(0, min(a.y, b.y)); y <= end; y++ {
		row := rows[y]
		lo, hi := selectionSpan(row, y, width, a, b)
		part := row.text[lo:hi]
		if !row.soft {
			part = strings.TrimRight(part, " ")
		}
		out.WriteString(part)
		if y < end && !row.soft {
			out.WriteByte('\n')
		}
	}
	return strings.Trim(out.String(), "\n")
}
