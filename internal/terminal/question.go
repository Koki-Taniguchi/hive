package terminal

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
)

func (c Client) ask(ctx context.Context, in lineReader, q agent.Question) []string {
	if ctx.Err() != nil || !q.Valid() {
		return nil
	}
	st := c.style()
	fmt.Fprintf(c.Err, "\n%s %s\n%s\n", st.boldCyan(fmt.Sprintf("[Question %s · %s]", field(q.Run), field(q.Origin))), st.bold(field(q.Header)), field(q.Text))
	for i, o := range q.Options {
		fmt.Fprintf(c.Err, "  %s %q  %s\n", st.bold(fmt.Sprintf("%d.", i+1)), o.Label, st.dim(field(o.Description)))
	}
	fmt.Fprintln(c.Err, st.dim("Leave blank to skip. Never enter secrets."))
	if q.ConfirmSend {
		fmt.Fprintln(c.Err, st.yellow("Codex also uses this prompt for external app confirmations. You will be asked to confirm before sending."))
	}
	if values, ok := c.askOverlay(ctx, in, q); ok {
		return values
	}
	hint := "Answer"
	if len(q.Options) != 0 {
		hint = "Number"
		if q.Multiple {
			hint += " (comma-separated, e.g. 1,2)"
		}
		if q.Freeform {
			hint += " or =custom"
		}
	}
	for ctx.Err() == nil {
		line, err := c.readAnswer(ctx, in, hint+" > ")
		if err != nil || ctx.Err() != nil || strings.TrimSpace(line) == "" || line == "\x1b" {
			return nil
		}
		values := parseAnswer(q, line)
		if len(values) == 0 {
			fmt.Fprintln(c.Err, "Invalid answer, please try again.")
			continue
		}
		if q.ConfirmSend {
			if confirm, err := c.readAnswer(ctx, in, fmt.Sprintf(`Type "yes" to send %q to Codex > `, values)); err != nil || ctx.Err() != nil || confirm != "yes" {
				return nil
			}
		}
		return values
	}
	return nil
}

// readAnswer edits an answer with the keys of the prompt. Ctrl+C cancels it.
// Without raw mode it reads a line that the terminal echoes after the prompt.
// The echo is not recorded, so the rows above can no longer be found.
func (c Client) readAnswer(ctx context.Context, in lineReader, prompt string) (string, error) {
	w, recorded := c.Err.(*selectionWriter)
	if reader, ok := in.(*lineinput.Reader); ok && c.Raw != nil {
		if lineinput.VisibleWidth(prompt) >= c.width() {
			// The editor has no room for it.
			fmt.Fprintln(c.Err, strings.TrimSuffix(prompt, " > "))
			prompt = "> "
		}
		// The rest of a paste that started elsewhere is not an answer.
		pasting := reader.Pasting()
		ed := &lineinput.Editor{
			Reader:  reader,
			Out:     c.Err,
			Width:   c.Width,
			Resize:  c.Resize,
			IsFile:  c.IsFile,
			ANSI:    c.ANSI,
			OnCtrlC: func(bool) bool { return true },
			OnEvent: func(k lineinput.Key) bool {
				if pasting && k.Kind != lineinput.KeyCtrlC {
					pasting = k.Kind != lineinput.KeyPasteEnd
					return true
				}
				return recorded && w.s.handle(k)
			},
		}
		raw := c.Raw
		if recorded {
			raw = w.s.enable
		}
		if restore, err := raw(); err == nil {
			ed.Raw = func() (func(), error) { return restore, nil }
			return ed.Edit(ctx, prompt)
		}
	}
	fmt.Fprint(c.Err, prompt)
	line, err := in.ReadLine(ctx)
	if recorded {
		w.s.mu.Lock()
		w.s.record("\n")
		w.s.settle()
		w.s.mu.Unlock()
	}
	return line, err
}

func parseAnswer(q agent.Question, line string) []string {
	if len(q.Options) == 0 {
		return q.Check([]string{line})
	}
	if text, ok := strings.CutPrefix(line, "="); ok && q.Freeform {
		return q.Check([]string{text})
	}
	var values []string
	for part := range strings.SplitSeq(line, ",") {
		id := strings.TrimSpace(part)
		n, err := strconv.Atoi(id)
		if err != nil || n < 1 || n > len(q.Options) || strconv.Itoa(n) != id || len(values) >= len(q.Options) {
			return nil
		}
		values = append(values, q.Options[n-1].Label)
	}
	return q.Check(values)
}
