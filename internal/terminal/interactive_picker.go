package terminal

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/Koki-Taniguchi/hive/internal/lineinput"
)

const pickerPageSize = 10

type pickerItem struct {
	key    string
	label  string
	search string
	active bool
}

// pickInteractive runs an arrow-key, incrementally filterable selector when
// raw terminal mode is available. It returns handled=false when raw mode is
// unavailable so callers can fall back to line-based numeric selection.
func (c Client) pickInteractive(ctx context.Context, in lineReader, title string, items []pickerItem) (index int, handled bool, err error) {
	return c.pickUpdating(ctx, in, title, items, nil, nil)
}

func (c Client) pickUpdating(ctx context.Context, in lineReader, title string, items []pickerItem, updates <-chan struct{}, reload func() []pickerItem) (index int, handled bool, err error) {
	reader, ok := in.(*lineinput.Reader)
	if !ok || c.Raw == nil || len(items) == 0 {
		return -1, false, nil
	}
	restore, err := c.Raw()
	if err != nil {
		return -1, false, nil
	}
	defer restore()

	st := c.style()

	var query []rune
	matched := filterPickerItems(items, "")
	cursor := 0
	offset := 0

	menu := c.showMenu(reader, c.Out, func(maxW int) []string {
		var rows []string
		header := fmt.Sprintf("%s  %s  %s", st.boldCyan(title), st.dim(fmt.Sprintf("(%d/%d)", len(matched), len(items))), st.dim("↑/↓ select · Enter confirm · Esc cancel"))
		rows = append(rows, header)
		rows = append(rows, st.cyan("Filter › ")+string(query))

		if len(matched) == 0 {
			rows = append(rows, st.dim("  No matching items"))
		} else {
			if cursor < offset {
				offset = cursor
			}
			if cursor >= offset+pickerPageSize {
				offset = cursor - pickerPageSize + 1
			}
			end := min(offset+pickerPageSize, len(matched))
			maxText := max(0, maxW-4)
			for i := offset; i < end; i++ {
				item := items[matched[i]]
				text := truncateCells(item.label, maxText)
				mark := "  "
				if item.active {
					mark = "● "
				}
				if i == cursor {
					rows = append(rows, st.boldCyan("▸ "+mark+text))
				} else {
					rows = append(rows, "  "+st.dim(mark)+text)
				}
			}
			if len(matched) > pickerPageSize {
				rows = append(rows, st.dim(fmt.Sprintf("  %d–%d of %d", offset+1, end, len(matched))))
			}
		}
		return rows
	})
	defer menu.clear()
	menu.Updates = updates
	menu.OnUpdate = func() {
		next := reload()
		if slices.Equal(items, next) {
			return
		}
		var key string
		if len(matched) > 0 {
			key = items[matched[cursor]].key
		}
		items = next
		matched = filterPickerItems(items, string(query))
		cursor, offset = 0, 0
		for i, idx := range matched {
			if items[idx].key == key {
				cursor = i
				break
			}
		}
		menu.render()
	}
	for {
		k, kerr := menu.Next(ctx)
		if kerr != nil {
			if errors.Is(kerr, io.EOF) {
				return -1, true, nil
			}
			return -1, true, kerr
		}
		switch k.Kind {
		case lineinput.KeyEscape, lineinput.KeyCtrlC, lineinput.KeyCtrlD:
			return -1, true, nil
		case lineinput.KeyEnter:
			if len(matched) == 0 {
				continue
			}
			chosen := matched[cursor]
			return chosen, true, nil
		case lineinput.KeyUp, lineinput.KeyCtrlP:
			if len(matched) > 0 {
				cursor = (cursor - 1 + len(matched)) % len(matched)
				menu.render()
			}
		case lineinput.KeyDown, lineinput.KeyCtrlN:
			if len(matched) > 0 {
				cursor = (cursor + 1) % len(matched)
				menu.render()
			}
		case lineinput.KeyBackspace:
			if len(query) > 0 {
				query = query[:len(query)-1]
				matched = filterPickerItems(items, string(query))
				cursor, offset = 0, 0
				menu.render()
			}
		case lineinput.KeyCtrlU:
			if len(query) > 0 {
				query = nil
				matched = filterPickerItems(items, "")
				cursor, offset = 0, 0
				menu.render()
			}
		case lineinput.KeyRune:
			query = append(query, k.Rune)
			matched = filterPickerItems(items, string(query))
			cursor, offset = 0, 0
			menu.render()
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

// tailCells keeps the end of s, which is where new text arrives.
func tailCells(s string, maxWidth int) string {
	if lineinput.VisibleWidth(s) <= maxWidth {
		return s
	}
	start, w := len(s), 1
	for start > 0 {
		r, n := utf8.DecodeLastRuneInString(s[:start])
		if w += lineinput.RuneWidth(r); w > maxWidth {
			break
		}
		start -= n
	}
	return "…" + s[start:]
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
