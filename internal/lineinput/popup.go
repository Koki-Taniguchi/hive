package lineinput

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
)

const maxPopupRows = 6

// PopupItem is one selectable entry inside the composer's inline popup.
type PopupItem struct {
	Label       string // primary text (left column)
	Description string // optional secondary text (right column)
	Insert      string // replacement text inserted into the buffer
	Submit      bool   // submit immediately when accepted with Enter
}

// Popup describes an active contextual menu beneath the composer.
type Popup struct {
	Title string
	Start int // rune index in buffer replaced when an item is accepted
	Items []PopupItem
}

func (e *Editor) refreshPopup(st *editState) {
	if st.histSearch {
		st.popup = e.buildHistoryPopup(st.histQuery)
		st.clampPopup()
		return
	}
	if st.popupDismissed || e.Popup == nil {
		st.popup = Popup{}
		st.popupIdx = 0
		return
	}
	st.popup = e.Popup(string(st.buf[:st.cursor]))
	st.clampPopup()
}

// Preserve the highlighted completion when a new catalog reorders entries.
func (e *Editor) reloadPopup(st *editState) bool {
	old, idx := st.popup, st.popupIdx
	e.refreshPopup(st)
	if old.Title == st.popup.Title && old.Start == st.popup.Start && slices.Equal(old.Items, st.popup.Items) {
		return false
	}
	if idx >= 0 && idx < len(old.Items) {
		for i, item := range st.popup.Items {
			if item.Insert == old.Items[idx].Insert {
				st.popupIdx = i
				break
			}
		}
	}
	return true
}

func (e *Editor) buildHistoryPopup(query []rune) Popup {
	q := strings.ToLower(strings.TrimSpace(string(query)))
	tokens := strings.Fields(q)
	var items []PopupItem
	for _, entry := range slices.Backward(e.history) {

		lower := strings.ToLower(entry)
		ok := true
		for _, tok := range tokens {
			if !strings.Contains(lower, tok) {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		label := strings.NewReplacer("\n", " ↵ ", "\t", " ").Replace(CollapseImages(entry))
		items = append(items, PopupItem{
			Label:  label,
			Insert: entry,
		})
	}
	title := "History search"
	if len(query) > 0 {
		title += ": " + string(query)
	}
	return Popup{Title: title, Start: 0, Items: items}
}

func (s *editState) clampPopup() {
	if len(s.popup.Items) == 0 {
		s.popupIdx = 0
		return
	}
	if s.popupIdx >= len(s.popup.Items) {
		s.popupIdx = len(s.popup.Items) - 1
	}
	if s.popupIdx < 0 {
		s.popupIdx = 0
	}
}

func (s *editState) acceptPopup(submit bool) bool {
	if len(s.popup.Items) == 0 {
		return false
	}
	item := s.popup.Items[s.popupIdx]
	if s.histSearch {
		s.setHistoryText(item.Insert)
		s.histSearch = false
		s.histQuery = nil
		s.popup = Popup{}
		s.popupIdx = 0
		return false
	}
	if s.popup.Start >= 0 && s.popup.Start <= s.cursor {
		s.replaceRange(s.popup.Start, s.cursor, item.Insert)
	}
	s.popup = Popup{}
	s.popupIdx = 0
	return submit && item.Submit
}

func sanitizePopupText(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return -1
		}
		return r
	}, s)
}

func (s *editState) renderPopup(b *strings.Builder) int {
	if !s.histSearch && len(s.popup.Items) == 0 {
		return 0
	}
	rows := 0
	if s.popup.Title != "" {
		b.WriteString("\r\n")
		header := fmt.Sprintf("  %s (%d)  ↑/↓ select · Tab/Enter confirm · Esc close", sanitizePopupText(s.popup.Title), len(s.popup.Items))
		header = truncateWidth(header, s.width)
		if s.ansi {
			b.WriteString("\033[2m")
			b.WriteString(header)
			b.WriteString("\033[0m")
		} else {
			b.WriteString(header)
		}
		rows++
	}
	if len(s.popup.Items) == 0 {
		b.WriteString("\r\n")
		msg := truncateWidth("  No matching items", s.width)
		if s.ansi {
			b.WriteString("\033[2m" + msg + "\033[0m")
		} else {
			b.WriteString(msg)
		}
		return rows + 1
	}

	// Calculate left column width across the ENTIRE filtered set (like Codex)
	// so columns never jitter while scrolling.
	colW := 0
	hasDesc := false
	for _, item := range s.popup.Items {
		colW = max(colW, VisibleWidth(sanitizePopupText(item.Label)))
		if item.Description != "" {
			hasDesc = true
		}
	}
	// Drop the secondary column before it squeezes out the command name.
	hasDesc = hasDesc && s.width >= 20
	colW = min(colW, max(12, s.width/2))

	start := 0
	if s.popupIdx >= maxPopupRows {
		start = s.popupIdx - maxPopupRows + 1
	}
	end := min(len(s.popup.Items), start+maxPopupRows)

	for i := start; i < end; i++ {
		item := s.popup.Items[i]
		b.WriteString("\r\n")
		prefix := "  "
		if i == s.popupIdx {
			prefix = "▸ "
		}
		cleanLabel := sanitizePopupText(item.Label)
		var line string
		if hasDesc {
			label := truncateWidth(cleanLabel, colW)
			pad := max(1, colW-VisibleWidth(label)+2)
			rem := max(0, s.width-2-VisibleWidth(label)-pad)
			desc := truncateWidth(sanitizePopupText(item.Description), rem)
			if i == s.popupIdx && s.ansi {
				line = "\033[1;36m" + prefix + label + "\033[0m" + strings.Repeat(" ", pad) + "\033[36m" + desc + "\033[0m"
			} else if s.ansi {
				line = prefix + label + strings.Repeat(" ", pad) + "\033[2m" + desc + "\033[0m"
			} else {
				line = prefix + label + strings.Repeat(" ", pad) + desc
			}
		} else {
			prefix = truncateWidth(prefix, s.width)
			label := truncateWidth(cleanLabel, s.width-VisibleWidth(prefix))
			if i == s.popupIdx && s.ansi {
				line = "\033[1;36m" + prefix + label + "\033[0m"
			} else {
				line = prefix + label
			}
		}
		b.WriteString(line)
		rows++
	}
	return rows
}
