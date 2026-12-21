package terminal

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Koki-Taniguchi/hive/internal/lineinput"
)

// Offsets are bytes in plain text. The clipboard never sees style sequences,
// and reflow never counts a color change as a cell.
type selectionRow struct {
	text  string
	soft  bool
	spans []selectionStyle
}

type selectionStyle struct {
	start, end int
	sgr        string
}

type screenPoint struct{ x, y int }

// Keep only printable text and numeric SGR. Never replay a title, link target,
// clipboard request or cursor command. Escape sequences may span writes.
type selectionFilter struct {
	state  byte
	params [48]byte
	n      int
	tail   string
}

func (f *selectionFilter) clean(s string, colors bool) string {
	if f.tail != "" {
		s, f.tail = f.tail+s, ""
	}
	var b strings.Builder
	b.Grow(len(s))
	for len(s) > 0 {
		c := s[0]
		switch f.state {
		case 0:
			if c >= ' ' && c < 0x7f {
				b.WriteByte(c)
				s = s[1:]
				continue
			}
			if c == '\033' {
				f.state = 'e'
				break
			}
			if !utf8.FullRuneInString(s) {
				f.tail = strings.Clone(s)
				return b.String()
			}
			r, n := utf8.DecodeRuneInString(s)
			if r == '\n' || r == '\t' || !unicode.IsControl(r) && !unicode.Is(unicode.Bidi_Control, r) {
				b.WriteRune(r)
			}
			s = s[n:]
			continue
		case 'e':
			switch c {
			case '[':
				f.state, f.n = '[', 0
			case ']', 'P', '^', '_', 'X':
				f.state = ']'
			default:
				f.state = 0
			}
		case '[':
			switch {
			case c >= 0x40 && c <= 0x7e:
				if colors && c == 'm' && f.n <= len(f.params) {
					b.WriteString("\033[")
					b.Write(f.params[:f.n])
					b.WriteByte('m')
				}
				f.state = 0
			case f.n < len(f.params) && (c >= '0' && c <= '9' || c == ';' || c == ':'):
				f.params[f.n] = c
				f.n++
			default:
				f.n = len(f.params) + 1
			}
		case ']':
			if c == '\a' {
				f.state = 0
			} else if c == '\033' {
				f.state = '\\'
			}
		case '\\':
			if c == '\\' {
				f.state = 0
			} else {
				f.state = ']'
			}
		}
		s = s[1:]
	}
	return b.String()
}

func plainSelection(s string) string {
	var f selectionFilter
	return f.clean(s, false)
}

// Each hard line in the scrollback has its own starting style. Soft wraps
// inherit the active style even when the preceding row is off screen.
func layoutSelection(dst *[]selectionRow, line string, width int) (rows int, sgr string) {
	var row selectionRow
	var b strings.Builder
	col, start := 0, 0
	span := func() {
		if sgr != "" && start < b.Len() {
			row.spans = append(row.spans, selectionStyle{start, b.Len(), sgr})
		}
		start = b.Len()
	}
	flush := func(soft bool) {
		if dst != nil {
			span()
			row.text, row.soft = b.String(), soft
			*dst = append(*dst, row)
			b.Reset()
			row = selectionRow{}
		}
		start, col = 0, 0
		rows++
	}
	for len(line) > 0 {
		if line[0] == '\033' {
			// Only filtered SGR sequences reach the layout.
			n := strings.IndexByte(line, 'm') + 1
			if n == 0 {
				break
			}
			span()
			code := line[:n]
			if code == ansiReset || code == "\033[m" {
				sgr = ""
			} else if len(sgr)+n <= 128 {
				sgr += code
			}
			line = line[n:]
			continue
		}
		r, n := utf8.DecodeRuneInString(line)
		line = line[n:]
		if r == '\t' {
			spaces := min(8-col%8, max(0, width-1-col))
			if dst != nil {
				b.WriteString(strings.Repeat(" ", spaces))
			}
			col += spaces
			continue
		}
		w := lineinput.RuneWidth(r)
		if col > 0 && w > 0 && col+w > width {
			flush(true)
		}
		if dst != nil {
			b.WriteRune(r)
		}
		col += w
	}
	flush(false)
	return rows, sgr
}

func wrapSelection(dst []selectionRow, line string, width int) []selectionRow {
	layoutSelection(&dst, line, width)
	return dst
}

// Paint each run independently. An inline reset must not end a selection,
// nor should the selection's reverse video bleed into the rest of a row.
func (r selectionRow) paint(b *strings.Builder, lo, hi int) {
	pos := 0
	write := func(end int, style string) {
		if pos >= end {
			return
		}
		b.WriteString(style)
		left, right := max(pos, lo), min(end, hi)
		if left < right {
			b.WriteString(r.text[pos:left])
			b.WriteString("\033[7m")
			b.WriteString(r.text[left:right])
			b.WriteString(ansiReset)
			pos = right
			if pos == end {
				return
			}
			b.WriteString(style)
		}
		b.WriteString(r.text[pos:end])
		if style != "" {
			b.WriteString(ansiReset)
		}
		pos = end
	}
	for _, span := range r.spans {
		write(span.start, "")
		write(span.end, span.sgr)
	}
	write(len(r.text), "")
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
