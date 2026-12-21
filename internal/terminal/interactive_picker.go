package terminal

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/lineinput"
)

const pickerPageSize = 10

type pickerItem struct {
	label  string
	search string
	active bool
}

// pickInteractive runs an arrow-key, incrementally filterable selector when
// raw terminal mode is available. It returns handled=false when raw mode is
// unavailable so callers can fall back to line-based numeric selection.
func (c Client) pickInteractive(ctx context.Context, in lineReader, title string, items []pickerItem) (index int, handled bool, err error) {
	reader, ok := in.(*lineinput.Reader)
	if !ok || c.Raw == nil || len(items) == 0 {
		return -1, false, nil
	}
	restore, err := c.Raw()
	if err != nil {
		return -1, false, nil
	}
	defer restore()

	termWidth := func() int {
		if c.Width != nil {
			if w := c.Width(); w >= 24 {
				return w
			}
		}
		return 80
	}
	st := c.style()
	dec := (&lineinput.Editor{Reader: reader}).KeyDecoder()

	var query []rune
	matched := filterPickerItems(items, "")
	cursor := 0
	offset := 0
	var drawnWidths []int

	clearDrawn := func() {
		wNow := termWidth()
		if len(drawnWidths) > 0 {
			totalRows := 0
			for _, lw := range drawnWidths {
				totalRows += max(1, (lw+wNow-1)/wNow)
			}
			if up := totalRows - 1; up > 0 {
				fmt.Fprintf(c.Out, "\r\033[%dA\033[J", up)
			} else {
				fmt.Fprint(c.Out, "\r\033[J")
			}
			drawnWidths = nil
		} else {
			fmt.Fprint(c.Out, "\r\033[J")
		}
	}

	render := func() {
		clearDrawn()
		width := termWidth()
		maxW := max(16, width-1)
		var b strings.Builder
		var widths []int
		writeRow := func(row string) {
			trimmed := truncateANSI(row, maxW)
			if len(widths) > 0 {
				b.WriteString("\r\n")
			}
			b.WriteString(trimmed)
			widths = append(widths, max(1, lineinput.VisibleWidth(trimmed)))
		}
		header := fmt.Sprintf("%s  %s  %s", st.boldCyan(title), st.dim(fmt.Sprintf("(%d/%d)", len(matched), len(items))), st.dim("↑/↓ select · Enter confirm · Esc cancel"))
		writeRow(header)
		writeRow(st.cyan("Filter › ") + string(query))

		if len(matched) == 0 {
			writeRow(st.dim("  No matching items"))
		} else {
			if cursor < offset {
				offset = cursor
			}
			if cursor >= offset+pickerPageSize {
				offset = cursor - pickerPageSize + 1
			}
			end := min(offset+pickerPageSize, len(matched))
			maxText := max(16, maxW-4)
			for i := offset; i < end; i++ {
				item := items[matched[i]]
				text := truncateCells(item.label, maxText)
				mark := "  "
				if item.active {
					mark = "● "
				}
				if i == cursor {
					writeRow(st.boldCyan("▸ " + mark + text))
				} else {
					writeRow("  " + st.dim(mark) + text)
				}
			}
			if len(matched) > pickerPageSize {
				writeRow(st.dim(fmt.Sprintf("  %d–%d of %d", offset+1, end, len(matched))))
			}
		}
		fmt.Fprint(c.Out, b.String())
		drawnWidths = widths
	}

	render()
	for {
		k, kerr := dec.Next(ctx)
		if kerr != nil {
			clearDrawn()
			if errors.Is(kerr, io.EOF) {
				return -1, true, nil
			}
			return -1, true, kerr
		}
		switch k.Kind {
		case lineinput.KeyEscape, lineinput.KeyCtrlC, lineinput.KeyCtrlD:
			clearDrawn()
			return -1, true, nil
		case lineinput.KeyEnter:
			if len(matched) == 0 {
				continue
			}
			chosen := matched[cursor]
			clearDrawn()
			return chosen, true, nil
		case lineinput.KeyUp, lineinput.KeyCtrlP:
			if len(matched) > 0 {
				cursor = (cursor - 1 + len(matched)) % len(matched)
				render()
			}
		case lineinput.KeyDown, lineinput.KeyCtrlN:
			if len(matched) > 0 {
				cursor = (cursor + 1) % len(matched)
				render()
			}
		case lineinput.KeyBackspace:
			if len(query) > 0 {
				query = query[:len(query)-1]
				matched = filterPickerItems(items, string(query))
				cursor, offset = 0, 0
				render()
			}
		case lineinput.KeyCtrlU:
			if len(query) > 0 {
				query = nil
				matched = filterPickerItems(items, "")
				cursor, offset = 0, 0
				render()
			}
		case lineinput.KeyRune:
			query = append(query, k.Rune)
			matched = filterPickerItems(items, string(query))
			cursor, offset = 0, 0
			render()
		}
	}
}

func filterPickerItems(items []pickerItem, query string) []int {
	tokens := strings.Fields(strings.ToLower(query))
	out := make([]int, 0, len(items))
	for i, item := range items {
		ok := true
		for _, tok := range tokens {
			if !strings.Contains(item.search, tok) {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, i)
		}
	}
	return out
}

func truncateCells(s string, maxWidth int) string {
	if maxWidth <= 0 {
		return ""
	}
	if lineinput.VisibleWidth(s) <= maxWidth {
		return s
	}
	limit := maxWidth - 1
	var b strings.Builder
	w := 0
	for _, r := range s {
		rw := lineinput.RuneWidth(r)
		if w+rw > limit {
			b.WriteRune('…')
			return b.String()
		}
		b.WriteRune(r)
		w += rw
	}
	return s
}
