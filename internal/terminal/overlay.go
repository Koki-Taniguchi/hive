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
	drawn := 0

	clear := func() {
		if drawn > 0 {
			fmt.Fprintf(w, "\r\033[%dA\033[J", drawn)
			drawn = 0
		} else {
			fmt.Fprint(w, "\r\033[J")
		}
	}

	render := func() {
		clear()
		var b strings.Builder
		b.WriteString(st.dim("╭─ "))
		b.WriteString(st.boldYellow(title))
		b.WriteString(st.dim("  (↑/↓ 選択 · Enter 決定 · Esc 拒否)"))
		lines := 1
		for i, ch := range choices {
			b.WriteString("\r\n")
			b.WriteString(st.dim("│ "))
			prefix := "  "
			if i == cursor {
				prefix = "▸ "
			}
			text := ch.label
			if ch.desc != "" {
				text += "  " + st.dim(ch.desc)
			}
			if i == cursor {
				b.WriteString(st.boldCyan(prefix + ch.label))
				if ch.desc != "" {
					b.WriteString("  " + st.dim(ch.desc))
				}
			} else {
				b.WriteString(prefix + text)
			}
			lines++
		}
		b.WriteString("\r\n")
		b.WriteString(st.dim("╰────────────────────────────────────────"))
		lines++
		fmt.Fprint(w, b.String())
		drawn = lines - 1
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

func (c Client) reviewOverlay(ctx context.Context, in lineReader, a agent.Approval) (agent.Decision, bool) {
	choices := []overlayChoice{
		{key: 'y', label: "[y] 今回のみ許可", desc: "この操作だけを実行"},
		{key: 'n', label: "[n] 拒否", desc: "実行せずに戻す"},
	}
	if a.Feedback {
		choices = append(choices, overlayChoice{key: 'r', label: "[r] 理由を添えて拒否", desc: "修正方針をエージェントへ伝える"})
	}
	idx, handled := c.chooseOverlay(ctx, c.Err, in, "承認を選択", choices)
	if !handled {
		return agent.Decision{}, false
	}
	st := c.style()
	// On a styled terminal the decision hangs under the approval card.
	hang := ""
	if st.on {
		hang = "  " + st.dim("⎿") + " "
	}
	switch idx {
	case 0:
		fmt.Fprintln(c.Err, hang+st.green("✓ 許可しました"))
		return agent.Decision{Allow: true}, true
	case 2:
		fmt.Fprint(c.Err, hang+st.yellow("拒否理由 > "))
		reason, err := in.ReadLine(ctx)
		if err != nil || ctx.Err() != nil || strings.TrimSpace(reason) == "" {
			fmt.Fprintln(c.Err, hang+st.red("✗ 拒否しました"))
			return agent.Decision{}, true
		}
		fmt.Fprintln(c.Err, hang+st.yellow("✗ 理由を添えて拒否しました"))
		return a.Check(agent.Decision{Message: reason}), true
	default:
		fmt.Fprintln(c.Err, hang+st.red("✗ 拒否しました"))
		return agent.Decision{}, true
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
		choices = append(choices, overlayChoice{label: "自由記述で回答", desc: "テキストを入力"})
	}
	declineIdx := len(choices)
	choices = append(choices, overlayChoice{label: "辞退", desc: "回答せずに続行"})

	idx, handled := c.chooseOverlay(ctx, c.Err, in, field(q.Header), choices)
	if !handled {
		return nil, false
	}
	if idx < 0 || idx == declineIdx {
		return nil, true
	}
	var values []string
	if idx == freeIdx {
		fmt.Fprint(c.Err, "自由記述 > ")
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
		confirmIdx, ok := c.chooseOverlay(ctx, c.Err, in, fmt.Sprintf("Codex に %q を送信しますか？", values[0]), []overlayChoice{
			{key: 'y', label: "[y] 送信する"},
			{key: 'n', label: "[n] 取り消す"},
		})
		if !ok || confirmIdx != 0 {
			return nil, true
		}
	}
	return values, true
}
