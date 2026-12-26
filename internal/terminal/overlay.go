package terminal

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
)

// dialogGrace is shorter than the time to see a dialog and react to it.
const dialogGrace = 300 * time.Millisecond

type dialogGraceKey struct{}

// withDialogGrace marks a dialog that opens on a key press, whose next key may
// have been typed before the dialog was visible.
func withDialogGrace(ctx context.Context) context.Context {
	return context.WithValue(ctx, dialogGraceKey{}, true)
}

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
	cursor := 0
	// Keys of a message in progress or a slash command must not pick a choice.
	interrupted, _ := ctx.Value(interruptedInput{}).(*busyComposer)
	typing := interrupted.isTyping()
	var early time.Time
	if grace, _ := ctx.Value(dialogGraceKey{}).(bool); grace || interrupted.firstDialog() {
		early = time.Now().Add(dialogGrace)
	}

	menu := c.showMenu(reader, w, func(maxW int) []string {
		var rows []string
		rows = append(rows, st.dim("╭─ ")+st.boldYellow(title)+st.dim("  (↑/↓ select · Enter confirm · Esc cancel)"))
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
			rows = append(rows, row)
		}
		if typing {
			rows = append(rows, st.dim("│ ")+st.yellow("Typing is ignored here. Press Enter first to choose."))
		}
		rows = append(rows, st.dim("╰"+strings.Repeat("─", maxW-1)))
		return rows
	})
	defer menu.clear()
	for {
		k, kerr := menu.Next(ctx)
		if kerr != nil || ctx.Err() != nil {
			return -1, true
		}
		// Escape may be meant for the interrupted box.
		cancel := k.Kind == lineinput.KeyCtrlC || k.Kind == lineinput.KeyCtrlD || k.Kind == lineinput.KeyEscape && interrupted == nil
		deadline := early
		if k.Kind == lineinput.KeyEscape && !early.IsZero() {
			deadline = early.Add(lineinput.EscapeTimeout)
		}
		if !typing && !cancel && time.Now().Before(deadline) {
			typing = true
			menu.render()
			continue
		}
		if k.Kind == lineinput.KeyPasteStart || k.Kind == lineinput.KeyPasteEnd {
			continue
		}
		if (typing || reader.Pasting()) && !cancel {
			if !reader.Pasting() && (k.Kind == lineinput.KeyEnter || k.Kind == lineinput.KeyEscape) {
				typing = false
				menu.render()
			}
			continue
		}
		switch k.Kind {
		case lineinput.KeyEscape, lineinput.KeyCtrlC, lineinput.KeyCtrlD:
			return -1, true
		case lineinput.KeyUp, lineinput.KeyCtrlP:
			cursor = (cursor - 1 + len(choices)) % len(choices)
			menu.render()
		case lineinput.KeyDown, lineinput.KeyCtrlN:
			cursor = (cursor + 1) % len(choices)
			menu.render()
		case lineinput.KeyEnter:
			return cursor, true
		case lineinput.KeyRune:
			if k.Rune == '/' {
				typing = true
				menu.render()
				continue
			}
			for i, ch := range choices {
				if ch.key != 0 && (k.Rune == ch.key || k.Rune == ch.key-'a'+'A') {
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
	wait, cancel := approvalWait(ctx, a)
	defer cancel()
	idx, handled := c.chooseOverlay(wait, c.Err, in, "Approve action", choices)
	if !handled {
		return agent.Decision{}, false, false
	}
	st := c.style()
	// On a styled terminal the decision hangs under the approval card.
	hang := ""
	if st.on {
		hang = "  " + st.dim("⎿") + " "
	}
	if idx < 0 && ctx.Err() == nil && wait.Err() != nil {
		return c.denyUnanswered(hang, a), false, true
	}
	switch idx {
	case 0:
		fmt.Fprintln(c.Err, hang+st.green("✓ Allowed"))
		return agent.Decision{Allow: true}, false, true
	case 2:
		fmt.Fprintln(c.Err, hang+st.green("✓ Allowed (always for this session)"))
		return agent.Decision{Allow: true}, true, true
	case 3:
		for {
			reason, err := c.readAnswer(ctx, in, hang+st.yellow("Feedback > "))
			if err != nil || ctx.Err() != nil || strings.TrimSpace(reason) == "" {
				fmt.Fprintln(c.Err, hang+st.red("✗ Denied"))
				return agent.Decision{}, false, true
			}
			// Feedback is a single line.
			if d := a.Check(agent.Decision{Message: strings.ReplaceAll(reason, "\n", " ")}); d.Message != "" {
				fmt.Fprintln(c.Err, hang+st.yellow("✗ Denied with feedback"))
				return d, false, true
			}
			fmt.Fprintln(c.Err, "Invalid feedback (max 4096 bytes), please try again.")
		}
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
		for {
			text, err := c.readAnswer(ctx, in, "Answer > ")
			if err != nil || ctx.Err() != nil || strings.TrimSpace(text) == "" {
				return nil, true
			}
			if values = q.Check([]string{text}); len(values) != 0 {
				break
			}
			fmt.Fprintln(c.Err, "Invalid answer (max 4096 bytes), please try again.")
		}
	} else {
		values = q.Check([]string{q.Options[idx].Label})
	}
	if len(values) == 0 {
		return nil, true
	}
	if q.ConfirmSend {
		confirmIdx, ok := c.chooseOverlay(withDialogGrace(ctx), c.Err, in, fmt.Sprintf("Send %q to Codex?", values[0]), []overlayChoice{
			{key: 'y', label: "[y] Send"},
			{key: 'n', label: "[n] Cancel"},
		})
		if !ok || confirmIdx != 0 {
			return nil, true
		}
	}
	return values, true
}
