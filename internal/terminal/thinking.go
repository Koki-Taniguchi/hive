package terminal

import (
	"fmt"
	"io"
	"strings"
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
	p.buf.WriteString(delta)
	s := p.buf.String()
	var printed bool
	for {
		idx := strings.IndexByte(s, '\n')
		if idx < 0 {
			break
		}
		if p.emitLine(s[:idx], beforePrint) {
			printed = true
		}
		s = s[idx+1:]
	}
	p.buf.Reset()
	p.buf.WriteString(s)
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
	if !p.verbose && p.shownLines >= maxInlineThoughtLines {
		if !p.clipped {
			p.clipped = true
			if beforePrint != nil {
				beforePrint()
			}
			fmt.Fprintf(p.w, "  %s %s\n", p.st.dim("│"), p.st.dim("… (thinking continues)"))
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
		fmt.Fprintf(p.w, "%s %s\n", p.st.dim("💭"), p.st.dim(label))
	}
	limit := 72
	if p.maxW != nil {
		if w := p.maxW(); w >= 24 {
			limit = w - 6
		}
	}
	fmt.Fprintf(p.w, "  %s %s\n", p.st.dim("│"), p.st.dim(truncateCells(line, limit)))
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
