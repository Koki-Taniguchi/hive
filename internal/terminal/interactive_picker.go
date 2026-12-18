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

	width := 80
	if c.Width != nil {
		if w := c.Width(); w >= 24 {
			width = w
		}
	}
	st := c.style()
	dec := (&lineinput.Editor{Reader: reader}).KeyDecoder()

	var query []rune
	matched := filterPickerItems(items, "")
	cursor := 0
	offset := 0
	drawnLines := 0

	clearDrawn := func() {
		if drawnLines > 0 {
			fmt.Fprintf(c.Out, "\r\033[%dA\033[J", drawnLines)
			drawnLines = 0
		} else {
			fmt.Fprint(c.Out, "\r\033[J")
		}
	}

	render := func() {
		clearDrawn()
		var b strings.Builder
		header := fmt.Sprintf("%s  %s  %s", st.boldCyan(title), st.dim(fmt.Sprintf("(%d/%d)", len(matched), len(items))), st.dim("↑/↓ select · Enter confirm · Esc cancel"))
		b.WriteString(header)
		b.WriteString("\r\n")
		b.WriteString(st.cyan("Filter › "))
		b.WriteString(string(query))
		lines := 2

		if len(matched) == 0 {
			b.WriteString("\r\n")
			b.WriteString(st.dim("  No matching items"))
			lines++
		} else {
			if cursor < offset {
				offset = cursor
			}
			if cursor >= offset+pickerPageSize {
				offset = cursor - pickerPageSize + 1
			}
			end := min(offset+pickerPageSize, len(matched))
			maxText := max(16, width-6)
			for i := offset; i < end; i++ {
				item := items[matched[i]]
				text := truncateCells(item.label, maxText)
				mark := "  "
				if item.active {
					mark = "● "
				}
				b.WriteString("\r\n")
				if i == cursor {
					b.WriteString(st.boldCyan("▸ " + mark + text))
				} else {
					b.WriteString("  " + st.dim(mark) + text)
				}
				lines++
			}
			if len(matched) > pickerPageSize {
				b.WriteString("\r\n")
				b.WriteString(st.dim(fmt.Sprintf("  %d–%d of %d", offset+1, end, len(matched))))
				lines++
			}
		}
		fmt.Fprint(c.Out, b.String())
		drawnLines = lines - 1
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
	var b strings.Builder
	w := 0
	for _, r := range s {
		rw := lineinput.RuneWidth(r)
		if w+rw > maxWidth {
			b.WriteRune('…')
			return b.String()
		}
		b.WriteRune(r)
		w += rw
	}
	return s
}
