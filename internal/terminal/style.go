package terminal

import (
	"fmt"
	"math"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/lineinput"
)

const ansiReset = "\033[0m"

// style applies ANSI SGR formatting only when enabled on a real terminal
// without NO_COLOR. When disabled, every helper returns the input unchanged so
// plain transcripts and piped output never contain escape codes.
type style struct {
	on bool
}

func (c Client) style() style {
	return style{on: c.ANSI && !c.NoColor}
}

// width is the layout width, never narrower than 40 cells.
func (c Client) width() int {
	if c.Width != nil {
		if w := c.Width(); w >= 40 {
			return w
		}
	}
	return 80
}

func (s style) wrap(code, text string) string {
	if !s.on || text == "" {
		return text
	}
	return "\033[" + code + "m" + text + ansiReset
}

func (s style) bold(text string) string       { return s.wrap("1", text) }
func (s style) dim(text string) string        { return s.wrap("2", text) }
func (s style) red(text string) string        { return s.wrap("31", text) }
func (s style) green(text string) string      { return s.wrap("32", text) }
func (s style) yellow(text string) string     { return s.wrap("33", text) }
func (s style) blue(text string) string       { return s.wrap("34", text) }
func (s style) magenta(text string) string    { return s.wrap("35", text) }
func (s style) cyan(text string) string       { return s.wrap("36", text) }
func (s style) boldRed(text string) string    { return s.wrap("1;31", text) }
func (s style) boldYellow(text string) string { return s.wrap("1;33", text) }
func (s style) boldCyan(text string) string   { return s.wrap("1;36", text) }

func (s style) provider(text string) string {
	if !s.on {
		return text
	}
	name, _, _ := strings.Cut(text, "/")
	switch name {
	case "codex":
		return s.green(text)
	case "claude":
		return s.magenta(text)
	case "agy", "antigravity":
		return s.cyan(text)
	case "pi":
		return s.yellow(text)
	default:
		return s.blue(text)
	}
}

func (s style) state(text string) string {
	if !s.on {
		return text
	}
	return s.tone(text)(text)
}

// tone picks the color state gives text, so a "●" can share it.
func (s style) tone(text string) func(string) string {
	low := strings.ToLower(text)
	switch {
	case strings.Contains(low, "failed"), strings.Contains(low, "declined"), strings.Contains(low, "denied"), strings.Contains(low, "limit"):
		return s.red
	case strings.Contains(low, "approval"), strings.Contains(low, "waiting"), strings.Contains(low, "interrupted"), strings.Contains(low, "unknown"), strings.Contains(low, "paused"):
		return s.yellow
	case strings.Contains(low, "running"), strings.Contains(low, "started"):
		return s.cyan
	case strings.Contains(low, "done"), strings.Contains(low, "completed"):
		return s.green
	case low == "idle":
		return s.dim
	default:
		return func(text string) string { return text }
	}
}

// usageBar renders a 10-cell progress bar when styling is enabled.
func (s style) usageBar(percent float64) string {
	if !s.on {
		return ""
	}
	const width = 10
	clamped := max(0, min(100, percent))
	filled := int(math.Round(clamped / 100 * width))
	bar := strings.Repeat("█", filled) + strings.Repeat("░", width-filled)
	switch {
	case clamped >= 90:
		return s.red("["+bar+"]") + " "
	case clamped >= 70:
		return s.yellow("["+bar+"]") + " "
	default:
		return s.green("["+bar+"]") + " "
	}
}

func (s style) diffLine(line string) string {
	safe := Safe(line)
	if !s.on {
		return safe
	}
	switch {
	case strings.HasPrefix(safe, "diff --git "), strings.HasPrefix(safe, "index "):
		return s.boldCyan(safe)
	case strings.HasPrefix(safe, "+++ "), strings.HasPrefix(safe, "--- "):
		return s.bold(safe)
	case strings.HasPrefix(safe, "@@ "):
		return s.cyan(safe)
	case strings.HasPrefix(safe, "+"):
		return s.green(safe)
	case strings.HasPrefix(safe, "-"):
		return s.red(safe)
	default:
		return safe
	}
}

func (s style) diffText(text string) string {
	if !s.on {
		return Safe(text)
	}
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = s.diffLine(line)
	}
	return strings.Join(lines, "\n")
}

func (s style) prompt(label, choice string) string {
	l, ch := field(label), field(choice)
	if !s.on {
		return fmt.Sprintf("[%s %s] › ", l, ch)
	}
	prov, rest, hasRest := strings.Cut(ch, " ")
	styledChoice := s.provider(prov)
	if hasRest {
		styledChoice += " " + s.dim(rest)
	}
	return s.dim("[") + s.bold(l) + " " + styledChoice + s.dim("]") + " " + s.boldCyan("›") + " "
}

// banner frames the session start on a styled terminal. choice is the next
// target as the prompt shows it; plain output keeps the one-line form.
func (s style) banner(dir, choice string, width int) string {
	d := field(dir)
	if !s.on {
		return fmt.Sprintf("hive  %s  (/help for commands)\n", d)
	}
	target := func(text string) string {
		prov, rest, ok := strings.Cut(text, " ")
		if ok {
			return s.provider(prov) + " " + s.dim(rest)
		}
		return s.provider(prov)
	}
	rows := []struct {
		text  string
		paint func(string) string
	}{
		{"✻ hive", s.boldCyan},
		{"", s.dim},
		{"  " + field(choice), target},
		{"  " + d, s.bold},
		{"", s.dim},
		{"  /help for commands · @ to mention or delegate", s.dim},
	}
	inner := 0
	for _, r := range rows {
		inner = max(inner, lineinput.VisibleWidth(r.text))
	}
	// Keep a one-cell margin inside each border and a steady minimum frame.
	inner = min(max(inner+2, 50), max(width, 24)-2)
	var b strings.Builder
	b.WriteString(s.dim("╭"+strings.Repeat("─", inner)+"╮") + "\n")
	for _, r := range rows {
		text := r.text
		if lineinput.VisibleWidth(text) > inner-2 {
			text = truncateCells(text, inner-2)
		}
		pad := strings.Repeat(" ", inner-2-lineinput.VisibleWidth(text))
		indent := len(text) - len(strings.TrimLeft(text, " "))
		b.WriteString(s.dim("│") + " " + text[:indent] + r.paint(text[indent:]) + pad + " " + s.dim("│") + "\n")
	}
	b.WriteString(s.dim("╰"+strings.Repeat("─", inner)+"╯") + "\n")
	return b.String()
}

// userTurn redraws a submitted prompt on a shaded band so each exchange has
// a visible start. Plain output keeps the editor's own echo.
func (s style) userTurn(text string) string {
	var b strings.Builder
	for i, line := range strings.Split(Safe(text), "\n") {
		mark := "  "
		if i == 0 {
			mark = "› "
		}
		if !s.on {
			b.WriteString(mark + line + "\n")
			continue
		}
		b.WriteString(s.wrap("48;5;236;38;5;255", " "+mark+line+" ") + "\n")
	}
	return b.String()
}

func (s style) errorLine(msg string) string {
	if !s.on {
		return "hive: " + Safe(msg)
	}
	return s.boldRed("hive:") + " " + s.red(Safe(msg))
}

// shortTarget compacts verbose provider/model IDs for high-density UI chrome
// (tool activity lines, turn summaries, routing headers, footer) while keeping
// every model distinguishable.
func shortTarget(raw string) string {
	prov, model, hasModel := strings.Cut(raw, "/")
	if !hasModel || model == "" {
		return raw
	}
	return prov + "/" + shortModelName(prov, model)
}

func shortModelName(prov, model string) string {
	switch model {
	case "gpt-6.3-astra":
		return "astra"
	case "gpt-6.0-luna":
		return "luna"
	case "gemini-4-neon-xhigh":
		return "neon-xh"
	case "gemini-4-neon-high":
		return "neon"
	case "gemini-4-hydrogen-medium":
		return "hydrogen"
	case "gemini-4-hydrogen-low":
		return "hydrogen-lo"
	case "deepseek/deepseek-chat":
		return "deepseek"
	}
	switch prov {
	case "claude":
		if rest, ok := strings.CutPrefix(model, "claude-"); ok && rest != "" {
			return rest
		}
	case "agy":
		if rest, ok := strings.CutPrefix(model, "gemini-4-"); ok && rest != "" {
			return rest
		}
	case "codex":
		if rest, ok := strings.CutPrefix(model, "gpt-"); ok && rest != "" {
			return rest
		}
	}
	return model
}
