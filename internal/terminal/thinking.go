package terminal

import (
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
	lastLine    string
}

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
		if p.emitLine(line, beforePrint) {
			printed = true
		}
	})
	return printed
}

func (p *thoughtPrinter) flush(beforePrint func()) bool {
	if p == nil || p.buf.Len() == 0 {
		return false
	}
	printed := p.emitLine(p.buf.String(), beforePrint)
	p.buf.Reset()
	return printed
}

func (p *thoughtPrinter) resetBlock() {
	if p == nil {
		return
	}
	p.headerShown = false
	// The same words after a tool call are new reasoning, not a repeat.
	p.lastLine = ""
}

func (p *thoughtPrinter) emitLine(raw string, beforePrint func()) bool {
	line := normalizeThoughtLine(raw)
	if line == "" || line == p.lastLine {
		return false
	}
	p.lastLine = line
	width := lineinput.TerminalWidth(p.maxW)
	if beforePrint != nil {
		beforePrint()
	}
	if !p.headerShown {
		p.headerShown = true
		label := "Thinking"
		if p.agent != "" {
			label = p.agent + " · thinking"
		}
		fmt.Fprintln(p.w, truncateANSI(p.st.dim("💭")+" "+p.st.dim(label), width))
	}
	gutter := "  " + p.st.dim("│") + " "
	for _, part := range wrapProse(line, width-4) {
		fmt.Fprintln(p.w, gutter+p.st.dim(part))
	}
	return true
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
func writeChildThought(w io.Writer, st style, agent, raw string, width int) bool {
	text := normalizeThoughtLine(raw)
	if text == "" {
		return false
	}
	agentLabel := shortTarget(field(agent))
	head := fmt.Sprintf("  %s %s %s %s", st.dim("├─"), st.dim("💭"), st.provider(agentLabel), st.dim("· "))
	firstSpace := width - lineinput.VisibleWidth(head)
	firstRune, _ := utf8.DecodeRuneInString(text)
	var rest string
	if firstSpace >= max(1, lineinput.RuneWidth(firstRune)) {
		first := wrapProse(text, firstSpace)[0]
		fmt.Fprintln(w, head+st.dim(first))
		rest = strings.TrimPrefix(text[len(first):], " ")
	} else {
		fmt.Fprintln(w, truncateANSI(fmt.Sprintf("  %s %s %s", st.dim("├─"), st.dim("💭"), st.provider(agentLabel)), width))
		rest = text
	}
	if rest != "" {
		gutter := "  " + st.dim("│") + " "
		for _, part := range wrapProse(rest, width-4) {
			fmt.Fprintln(w, gutter+st.dim(part))
		}
	}
	return true
}

// writePlainThought renders stored reasoning for unstyled output such as piped
// `hive thread show`, keeping every non-blank line safe.
func writePlainThought(w io.Writer, raw string) {
	for row := range strings.SplitSeq(strings.TrimSuffix(raw, "\n"), "\n") {
		line := Safe(strings.TrimSuffix(row, "\r"))
		if strings.TrimSpace(line) == "" {
			continue
		}
		fmt.Fprintf(w, "  thinking │ %s\n", line)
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
