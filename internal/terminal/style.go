package terminal

import (
	"fmt"
	"math"
	"strings"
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

func (s style) wrap(code, text string) string {
	if !s.on || text == "" {
		return text
	}
	return "\033[" + code + "m" + text + ansiReset
}

func (s style) bold(text string) string        { return s.wrap("1", text) }
func (s style) dim(text string) string         { return s.wrap("2", text) }
func (s style) red(text string) string         { return s.wrap("31", text) }
func (s style) green(text string) string       { return s.wrap("32", text) }
func (s style) yellow(text string) string      { return s.wrap("33", text) }
func (s style) blue(text string) string        { return s.wrap("34", text) }
func (s style) magenta(text string) string     { return s.wrap("35", text) }
func (s style) cyan(text string) string        { return s.wrap("36", text) }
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
	switch {
	case strings.Contains(text, "失敗"), strings.Contains(text, "拒否"), strings.Contains(text, "上限"), strings.HasPrefix(text, "failed"):
		return s.red(text)
	case strings.Contains(text, "承認待ち"), strings.Contains(text, "回答待ち"), strings.Contains(text, "中断"), strings.Contains(text, "不明"), strings.HasPrefix(text, "interrupted"):
		return s.yellow(text)
	case strings.Contains(text, "実行中"), strings.HasPrefix(text, "running"):
		return s.cyan(text)
	case strings.Contains(text, "完了"), strings.HasPrefix(text, "completed"):
		return s.green(text)
	case text == "待機":
		return s.dim(text)
	default:
		return text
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

func (s style) banner(dir string) string {
	d := field(dir)
	if !s.on {
		return fmt.Sprintf("hive  %s  /help で操作一覧\n", d)
	}
	return fmt.Sprintf("%s  %s  %s\n", s.boldCyan("hive"), s.bold(d), s.dim("/help で操作一覧"))
}

func (s style) errorLine(msg string) string {
	if !s.on {
		return "hive: " + Safe(msg)
	}
	return s.boldRed("hive:") + " " + s.red(Safe(msg))
}

// markdown applies lightweight terminal styling to headings, blockquotes, and
// fenced code blocks when ANSI styling is enabled.
func (s style) markdown(text string) string {
	safe := Safe(text)
	if !s.on {
		return safe
	}
	lines := strings.Split(safe, "\n")
	inFence := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
			lines[i] = s.dim(line)
			continue
		}
		if inFence {
			lines[i] = s.cyan(line)
			continue
		}
		switch {
		case strings.HasPrefix(line, "# "), strings.HasPrefix(line, "## "), strings.HasPrefix(line, "### "):
			lines[i] = s.boldCyan(line)
		case strings.HasPrefix(line, "> "):
			lines[i] = s.dim(line)
		}
	}
	return strings.Join(lines, "\n")
}
