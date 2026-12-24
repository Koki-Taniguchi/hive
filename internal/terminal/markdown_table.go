package terminal

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/Koki-Taniguchi/hive/internal/lineinput"
)

func (m *markdownStream) flushTable() {
	if len(m.tableLines) == 0 {
		return
	}
	rows := m.tableLines
	m.tableLines = nil
	m.blank = false

	if len(rows) < 2 || !isTableSeparator(rows[1]) {
		for _, r := range rows {
			fmt.Fprintln(m.w, m.formatInline(r))
		}
		return
	}

	parsed := make([][]string, 0, len(rows)-1)
	colCount := 0
	for i, r := range rows {
		if i == 1 {
			continue
		}
		cells := splitTableCells(r)
		colCount = max(colCount, len(cells))
		parsed = append(parsed, cells)
	}
	widths := make([]int, colCount)
	for r, row := range parsed {
		for c, cell := range row {
			if r == 0 {
				row[c] = m.st.bold(stripInlineMarkers(cell))
			} else {
				row[c] = m.formatInline(cell)
			}
			widths[c] = max(widths[c], tableCellWidth(row[c]))
		}
	}
	cols := lineinput.TerminalWidth(m.width)
	if !fitColumns(widths, cols) {
		// There isn't room for the borders and one wide rune per column.
		// Keep the text in reading order without a broken box.
		for _, row := range parsed {
			for _, line := range wrapTableCell(strings.Join(row, " | "), cols) {
				fmt.Fprintln(m.w, line)
			}
		}
		return
	}

	drawBorder := func(left, mid, right string) {
		var b strings.Builder
		b.WriteString(left)
		for i, w := range widths {
			if i > 0 {
				b.WriteString(mid)
			}
			b.WriteString(strings.Repeat("─", w+2))
		}
		b.WriteString(right)
		fmt.Fprintln(m.w, m.st.dim(b.String()))
	}

	drawBorder("┌", "┬", "┐")
	separator := m.st.dim("│")
	lines := make([][]string, colCount)
	for r, row := range parsed {
		height := 1
		for c, cell := range row {
			lines[c] = row[c : c+1]
			if len(cell) > widths[c] && tableCellWidth(cell) > widths[c] {
				lines[c] = wrapTableCell(cell, widths[c])
				height = max(height, len(lines[c]))
			}
		}
		for i := range height {
			var b strings.Builder
			b.WriteString(separator)
			for c, width := range widths {
				var cell string
				if c < len(row) && i < len(lines[c]) {
					cell = lines[c][i]
				}
				b.WriteByte(' ')
				b.WriteString(cell)
				b.WriteString(strings.Repeat(" ", width-tableCellWidth(cell)+1))
				b.WriteString(separator)
			}
			fmt.Fprintln(m.w, b.String())
		}
		if r == 0 && len(parsed) > 1 {
			drawBorder("├", "┼", "┤")
		}
	}
	drawBorder("└", "┴", "┘")
}

func isTableRow(trimmed string) bool {
	return strings.HasPrefix(trimmed, "|") && strings.HasSuffix(trimmed, "|") && strings.Count(trimmed, "|") >= 2
}

func isTableSeparator(trimmed string) bool {
	cells := splitTableCells(trimmed)
	if len(cells) == 0 {
		return false
	}
	for _, cell := range cells {
		c := strings.Trim(cell, ": -")
		if c != "" || !strings.Contains(cell, "-") {
			return false
		}
	}
	return true
}

func splitTableCells(row string) []string {
	inner := strings.TrimSuffix(strings.TrimPrefix(row, "|"), "|")
	parts := strings.Split(inner, "|")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}

// osc8Seq matches the OSC 8 open/close sequences writeHyperlink emits, which
// lineinput.VisibleWidth would otherwise count as visible text.
var osc8Seq = regexp.MustCompile(`\x1b\]8;;[^\x1b]*\x1b\\`)

func tableCellWidth(s string) int {
	if strings.Contains(s, "\x1b]") {
		s = osc8Seq.ReplaceAllString(s, "")
	}
	return lineinput.VisibleWidth(s)
}

// fitColumns keeps short fields at their natural width and shares the
// remaining space between long fields. Each column has two spaces and a rule.
func fitColumns(widths []int, cols int) bool {
	space := cols - 1 - 3*len(widths)
	needed := 0
	for _, w := range widths {
		needed += w
	}
	if needed <= space {
		return true
	}
	sorted := slices.Clone(widths)
	slices.Sort(sorted)
	for i, w := range sorted {
		limit := space / (len(sorted) - i)
		if w > limit {
			if limit < 2 {
				return false
			}
			for j := range widths {
				widths[j] = min(widths[j], limit)
			}
			return true
		}
		space -= w
	}
	return space >= 0
}

// wrapTableCell receives only the SGR and OSC 8 sequences emitted by the
// renderer. Close both at a line break so padding and borders cannot inherit
// a link or style, then restore them on the continuation line.
func wrapTableCell(s string, width int) []string {
	if len(s) <= width {
		return []string{s}
	}
	const endLink = "\x1b]8;;\x1b\\"
	var lines []string
	var line strings.Builder
	var link, sgr string
	cells := 0
	for len(s) > 0 {
		if strings.HasPrefix(s, "\x1b]") {
			n := strings.Index(s, "\x1b\\") + 2
			if n < 2 {
				break
			}
			link, s = s[:n], s[n:]
			line.WriteString(link)
			if link == endLink {
				link = ""
			}
			continue
		}
		if strings.HasPrefix(s, "\x1b[") {
			n := strings.IndexByte(s, 'm') + 1
			if n == 0 {
				break
			}
			sgr, s = s[:n], s[n:]
			line.WriteString(sgr)
			if sgr == ansiReset {
				sgr = ""
			}
			continue
		}
		r, n := utf8.DecodeRuneInString(s)
		w := lineinput.RuneWidth(r)
		if cells > 0 && cells+w > width {
			if sgr != "" {
				line.WriteString(ansiReset)
			}
			if link != "" {
				line.WriteString(endLink)
			}
			lines = append(lines, line.String())
			line.Reset()
			line.WriteString(link)
			line.WriteString(sgr)
			cells = 0
		}
		line.WriteRune(r)
		cells += w
		s = s[n:]
	}
	return append(lines, line.String())
}
