package terminal

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
)

type overlayChoice struct {
	key   rune // optional quick hotkey
	label string
	desc  string
}

// chooseOverlay renders a Codex-style keyboard-navigable card on w when raw
// terminal mode is available. It returns handled=false when raw mode is
// unavailable so callers fall back to cooked-mode line input.
func (c Client) chooseOverlay(ctx context.Context, w io.Writer, in lineReader, title string, choices []overlayChoice) (index int, handled bool) {
	reader, ok := in.(*lineinput.Reader)
	if !ok || c.Raw == nil || len(choices) == 0 {
		return -1, false
	}
	restore, err := c.Raw()
	if err != nil {
		return -1, false
	}
	defer restore()

	st := c.style()
	dec := (&lineinput.Editor{Reader: reader}).KeyDecoder()
	cursor := 0
	var drawnWidths []int

	termWidth := func() int {
		if c.Width != nil {
			if cols := c.Width(); cols >= 20 {
				return cols
			}
		}
		return 80
	}

	clear := func() {
		wNow := termWidth()
		if len(drawnWidths) > 0 {
			totalRows := 0
			for _, lw := range drawnWidths {
				totalRows += max(1, (lw+wNow-1)/wNow)
			}
			if up := totalRows - 1; up > 0 {
				fmt.Fprintf(w, "\r\033[%dA\033[J", up)
			} else {
				fmt.Fprint(w, "\r\033[J")
			}
			drawnWidths = nil
		} else {
			fmt.Fprint(w, "\r\033[J")
		}
	}

	render := func() {
		clear()
		maxW := max(16, termWidth()-1)
		var b strings.Builder
		var widths []int
		writeRow := func(row string) {
			trimmed := truncateANSI(row, maxW)
			if len(widths) > 0 {
				b.WriteString("\r\n")
			}
			b.WriteString(trimmed)
			widths = append(widths, max(1, lineinput.VisibleWidth(trimmed)))
		}
		writeRow(st.dim("╭─ ") + st.boldYellow(title) + st.dim("  (↑/↓ select · Enter confirm · Esc cancel)"))
		for i, ch := range choices {
			prefix := "  "
			if i == cursor {
				prefix = "▸ "
			}
			var row string
			if i == cursor {
				row = st.dim("│ ") + st.boldCyan(prefix+ch.label)
				if ch.desc != "" {
					row += "  " + st.dim(ch.desc)
				}
			} else {
				row = st.dim("│ ") + prefix + ch.label
				if ch.desc != "" {
					row += "  " + st.dim(ch.desc)
				}
			}
			writeRow(row)
		}
		writeRow(st.dim("╰" + strings.Repeat("─", min(40, max(10, maxW-1)))))
		fmt.Fprint(w, b.String())
		drawnWidths = widths
	}

	render()
	for {
		k, kerr := dec.Next(ctx)
		if kerr != nil || ctx.Err() != nil {
			clear()
			return -1, true
		}
		switch k.Kind {
		case lineinput.KeyEscape, lineinput.KeyCtrlC, lineinput.KeyCtrlD:
			clear()
			return -1, true
		case lineinput.KeyUp, lineinput.KeyCtrlP:
			cursor = (cursor - 1 + len(choices)) % len(choices)
			render()
		case lineinput.KeyDown, lineinput.KeyCtrlN:
			cursor = (cursor + 1) % len(choices)
			render()
		case lineinput.KeyEnter:
			clear()
			return cursor, true
		case lineinput.KeyRune:
			for i, ch := range choices {
				if ch.key != 0 && (k.Rune == ch.key || k.Rune == ch.key-'a'+'A') {
					clear()
					return i, true
				}
			}
		}
	}
}

func (c Client) reviewOverlay(ctx context.Context, in lineReader, a agent.Approval) (agent.Decision, bool, bool) {
	choices := []overlayChoice{
		{key: 'y', label: "[y] Allow once", desc: "Run this action once"},
		{key: 'n', label: "[n] Deny", desc: "Decline and return"},
		{key: 'a', label: "[a] Always allow (session)", desc: "Auto-allow this tool for this session"},
	}
	if a.Feedback {
		choices = append(choices, overlayChoice{key: 'r', label: "[r] Deny with feedback", desc: "Send guidance to the agent"})
	}
	idx, handled := c.chooseOverlay(ctx, c.Err, in, "Approve action", choices)
	if !handled {
		return agent.Decision{}, false, false
	}
	st := c.style()
	// On a styled terminal the decision hangs under the approval card.
	hang := ""
	if st.on {
		hang = "  " + st.dim("⎿") + " "
	}
	switch idx {
	case 0:
		fmt.Fprintln(c.Err, hang+st.green("✓ Allowed"))
		return agent.Decision{Allow: true}, false, true
	case 2:
		fmt.Fprintln(c.Err, hang+st.green("✓ Allowed (always for this session)"))
		return agent.Decision{Allow: true}, true, true
	case 3:
		fmt.Fprint(c.Err, hang+st.yellow("Feedback > "))
		reason, err := in.ReadLine(ctx)
		if err != nil || ctx.Err() != nil || strings.TrimSpace(reason) == "" {
			fmt.Fprintln(c.Err, hang+st.red("✗ Denied"))
			return agent.Decision{}, false, true
		}
		fmt.Fprintln(c.Err, hang+st.yellow("✗ Denied with feedback"))
		return a.Check(agent.Decision{Message: reason}), false, true
	default:
		fmt.Fprintln(c.Err, hang+st.red("✗ Denied"))
		return agent.Decision{}, false, true
	}
}

func (c Client) askOverlay(ctx context.Context, in lineReader, q agent.Question) ([]string, bool) {
	if len(q.Options) == 0 || q.Multiple {
		return nil, false
	}
	choices := make([]overlayChoice, 0, len(q.Options)+2)
	for i, o := range q.Options {
		var key rune
		if i < 9 {
			key = rune('1' + i)
		}
		choices = append(choices, overlayChoice{
			key:   key,
			label: fmt.Sprintf("%d. %s", i+1, field(o.Label)),
			desc:  field(o.Description),
		})
	}
	freeIdx := -1
	if q.Freeform {
		freeIdx = len(choices)
		choices = append(choices, overlayChoice{label: "Custom answer", desc: "Type a freeform response"})
	}
	declineIdx := len(choices)
	choices = append(choices, overlayChoice{label: "Skip", desc: "Continue without answering"})

	idx, handled := c.chooseOverlay(ctx, c.Err, in, field(q.Header), choices)
	if !handled {
		return nil, false
	}
	if idx < 0 || idx == declineIdx {
		return nil, true
	}
	var values []string
	if idx == freeIdx {
		fmt.Fprint(c.Err, "Answer > ")
		text, err := in.ReadLine(ctx)
		if err != nil || ctx.Err() != nil || strings.TrimSpace(text) == "" {
			return nil, true
		}
		values = q.Check([]string{text})
	} else {
		values = q.Check([]string{q.Options[idx].Label})
	}
	if len(values) == 0 {
		return nil, true
	}
	if q.ConfirmSend {
		confirmIdx, ok := c.chooseOverlay(ctx, c.Err, in, fmt.Sprintf("Send %q to Codex?", values[0]), []overlayChoice{
			{key: 'y', label: "[y] Send"},
			{key: 'n', label: "[n] Cancel"},
		})
		if !ok || confirmIdx != 0 {
			return nil, true
		}
	}
	return values, true
}
