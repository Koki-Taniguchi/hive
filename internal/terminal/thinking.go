package terminal

import (
	"fmt"
	"io"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/lineinput"
)

const maxInlineThoughtLines = 6

// thoughtPrinter renders live reasoning lines in subtle dim styling so users
// can follow what the active agent is thinking without flooding the terminal.
// After each tool call the block resets so post-tool reasoning stays visible.
type thoughtPrinter struct {
	w       io.Writer
	st      style
	agent   string
	maxW    func() int
	verbose bool
	enabled bool

	buf         strings.Builder
	headerShown bool
	shownLines  int
	clipped     bool
	lastLine    string
}

func newThoughtPrinter(w io.Writer, st style, agent string, maxW func() int, verbose, enabled bool) *thoughtPrinter {
	if !enabled || !st.on {
		return nil
	}
	return &thoughtPrinter{
		w:       w,
		st:      st,
		agent:   shortTarget(agent),
		maxW:    maxW,
		verbose: verbose,
		enabled: enabled,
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
	p.shownLines = 0
	p.clipped = false
}

func (p *thoughtPrinter) emitLine(raw string, beforePrint func()) bool {
	line := normalizeThoughtLine(raw)
	if line == "" || line == p.lastLine {
		return false
	}
	p.lastLine = line
	width := lineinput.TerminalWidth(p.maxW)
	body := func(s string) string {
		return truncateANSI("  "+p.st.dim("│")+" "+p.st.dim(truncateCells(s, width-4)), width)
	}
	if !p.verbose && p.shownLines >= maxInlineThoughtLines {
		if !p.clipped {
			p.clipped = true
			if beforePrint != nil {
				beforePrint()
			}
			fmt.Fprintln(p.w, body("… (thinking continues)"))
			return true
		}
		return false
	}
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
	fmt.Fprintln(p.w, body(line))
	p.shownLines++
	return true
}

func normalizeThoughtLine(raw string) string {
	s := strings.TrimSpace(Safe(raw))
	s = strings.TrimLeft(s, "#>-* ")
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
