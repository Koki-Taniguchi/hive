package terminal

import (
	"cmp"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/Koki-Taniguchi/hive/internal/lineinput"
)

// thoughtPrinter renders reasoning lines in subtle dim styling, wrapping long
// prose to the terminal width. After each tool call the block resets so
// post-tool reasoning gets a fresh header.
type thoughtPrinter struct {
	w     io.Writer
	st    style
	agent string
	maxW  func() int

	buf         strings.Builder
	headerShown bool
	gap         bool // a blank row precedes the next paragraph
	below       bool // other output precedes the next header
	lastLine    string
	label       string // replaces "thinking" in the header
	// show prints rows, and tells where a translation can replace them.
	show func(rows, sgr string, render func(text string) string) *original
	// printed receives each line, and whether a new paragraph starts with it.
	printed func(line string, paragraph bool, at *original)
}

// A progress note keeps the dimmed color of the reasoning around it.
const (
	thoughtSGR = "2"
	noteSGR    = "2;4"
)

func newThoughtPrinter(w io.Writer, st style, agent string, maxW func() int, enabled bool) *thoughtPrinter {
	if !enabled || !st.on {
		return nil
	}
	return &thoughtPrinter{
		w:     w,
		st:    st,
		agent: shortTarget(agent),
		maxW:  maxW,
	}
}

func (p *thoughtPrinter) write(delta string, beforePrint func()) bool {
	if p == nil || delta == "" {
		return false
	}
	var printed bool
	consumeLines(&p.buf, delta, func(line string) {
		if p.emitLine(line, thoughtSGR, beforePrint) {
			printed = true
		}
	})
	return printed
}

func (p *thoughtPrinter) flush(beforePrint func()) bool {
	if p == nil || p.buf.Len() == 0 {
		return false
	}
	printed := p.emitLine(p.buf.String(), thoughtSGR, beforePrint)
	p.buf.Reset()
	return printed
}

// narrate prints one complete progress note, apart from the reasoning.
func (p *thoughtPrinter) narrate(text string, beforePrint func()) bool {
	if p == nil {
		return false
	}
	printed := p.flush(beforePrint)
	p.separate()
	p.lastLine = "" // a note may repeat the reasoning, and the reverse
	for line := range strings.Lines(text) {
		if p.emitLine(line, noteSGR, beforePrint) {
			printed = true
		}
	}
	p.separate()
	p.lastLine = ""
	return printed
}

func (p *thoughtPrinter) resetBlock() {
	if p == nil {
		return
	}
	p.headerShown, p.gap, p.below = false, false, true
	// The same words after a tool call are new reasoning, not a repeat.
	p.lastLine = ""
}

// separate starts the next line as a new paragraph.
func (p *thoughtPrinter) separate() {
	if p != nil {
		p.gap = p.headerShown
	}
}

func (p *thoughtPrinter) emitLine(raw, sgr string, beforePrint func()) bool {
	line := normalizeThoughtLine(raw)
	if line == "" {
		p.separate()
		return false
	}
	if line == p.lastLine {
		return false
	}
	p.lastLine = line
	paragraph := p.gap || !p.headerShown
	width := lineinput.TerminalWidth(p.maxW)
	if beforePrint != nil {
		beforePrint()
	}
	gap := p.gap && p.headerShown
	if !p.headerShown {
		p.headerShown = true
		if p.below {
			fmt.Fprintln(p.w)
		}
		label := p.label
		switch {
		case p.agent != "":
			label = p.agent + " · " + cmp.Or(label, "thinking")
		case label == "":
			label = "Thinking"
		}
		fmt.Fprintln(p.w, truncateANSI(p.st.dim("💭")+" "+p.st.dim(label), width))
	}
	p.gap = false
	rows := p.rows(line, sgr, gap)
	var at *original
	if p.show != nil {
		at = p.show(rows, sgr, func(text string) string { return p.translated(text, sgr, gap) })
	} else {
		fmt.Fprint(p.w, rows)
	}
	if p.printed != nil {
		p.printed(line, paragraph, at)
	}
	return true
}

// rows renders a line under a header. A gap separates it from the rows above.
func (p *thoughtPrinter) rows(line, sgr string, gap bool) string {
	gutter := "  " + p.st.dim("│")
	var b strings.Builder
	if gap {
		fmt.Fprintln(&b, gutter)
	}
	for _, part := range wrapProse(line, lineinput.TerminalWidth(p.maxW)-4) {
		fmt.Fprintln(&b, gutter+" "+p.st.wrap(sgr, part))
	}
	return b.String()
}

// translated renders the rows that take the place of one or more lines.
func (p *thoughtPrinter) translated(text, sgr string, gap bool) string {
	var b strings.Builder
	for raw := range strings.Lines(text) {
		line := normalizeThoughtLine(raw)
		if line == "" {
			gap = true
			continue
		}
		b.WriteString(p.rows(line, sgr, gap))
		gap = false
	}
	return b.String()
}

// wrapProse breaks at a space so words and numbers stay readable. Text with
// no space in the second half of a row, such as Japanese, breaks at the width.
func wrapProse(s string, width int) []string {
	var rows []string
	for {
		cells, space, cut := 0, 0, len(s)
		for i, r := range s {
			w := lineinput.RuneWidth(r)
			if cells > 0 && cells+w > width {
				cut = i
				break
			}
			if r == ' ' && cells >= width/2 {
				space = i
			}
			cells += w
		}
		if cut == len(s) {
			return append(rows, s)
		}
		if s[cut] != ' ' && space > 0 {
			cut = space
		}
		rows = append(rows, s[:cut])
		s = strings.TrimPrefix(s[cut:], " ")
	}
}

// writeChildThought prints a delegated subagent reasoning row, wrapping long
// text onto "  │ " continuation rows instead of clipping at the width.
func writeChildThought(w io.Writer, st style, agent, raw string, note bool, width int) bool {
	text := normalizeThoughtLine(raw)
	if text == "" {
		return false
	}
	sgr := thoughtSGR
	if note {
		sgr = noteSGR
	}
	agentLabel := shortTarget(field(agent))
	head := fmt.Sprintf("  %s %s %s %s", st.dim("├─"), st.dim("💭"), st.provider(agentLabel), st.dim("· "))
	firstSpace := width - lineinput.VisibleWidth(head)
	firstRune, _ := utf8.DecodeRuneInString(text)
	var rest string
	if firstSpace >= max(1, lineinput.RuneWidth(firstRune)) {
		first := wrapProse(text, firstSpace)[0]
		fmt.Fprintln(w, head+st.wrap(sgr, first))
		rest = strings.TrimPrefix(text[len(first):], " ")
	} else {
		fmt.Fprintln(w, truncateANSI(fmt.Sprintf("  %s %s %s", st.dim("├─"), st.dim("💭"), st.provider(agentLabel)), width))
		rest = text
	}
	if rest != "" {
		gutter := "  " + st.dim("│") + " "
		for _, part := range wrapProse(rest, width-4) {
			fmt.Fprintln(w, gutter+st.wrap(sgr, part))
		}
	}
	return true
}

// writePlainThought renders stored reasoning for unstyled output such as piped
// `hive thread show`, keeping every non-blank line safe.
func writePlainThought(w io.Writer, label, raw string) {
	for row := range strings.SplitSeq(strings.TrimSuffix(raw, "\n"), "\n") {
		line := Safe(strings.TrimSuffix(row, "\r"))
		if strings.TrimSpace(line) == "" {
			continue
		}
		fmt.Fprintf(w, "  %s │ %s\n", label, line)
	}
}

func normalizeThoughtLine(raw string) string {
	s := strings.TrimSpace(Safe(raw))
	// Drop only heading marks. A leading "-" can be a sign or a list item.
	if t := strings.TrimLeft(s, "#"); t == "" || t[0] == ' ' {
		s = t
	}
	s = strings.ReplaceAll(s, "**", "")
	s = strings.ReplaceAll(s, "`", "")
	return strings.Join(strings.Fields(s), " ")
}

func (c *Client) handleThinking(arg string) {
	st := c.style()
	switch strings.TrimSpace(arg) {
	case "":
		c.HideThinking = !c.HideThinking
	case "on":
		c.HideThinking = false
	case "off":
		c.HideThinking = true
	default:
		fmt.Fprintln(c.Err, "/thinking [on|off]")
		return
	}
	if c.HideThinking {
		fmt.Fprintln(c.Out, st.dim("Inline thinking display off (use /thinking on to re-enable)"))
		return
	}
	fmt.Fprintln(c.Out, st.green("💭 Inline thinking display enabled"))
}
