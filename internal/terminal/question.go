package terminal

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/agent"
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
		fmt.Fprint(c.Err, hint, " > ")
		line, err := c.readAnswer(ctx, in)
		if err != nil || ctx.Err() != nil || strings.TrimSpace(line) == "" || line == "\x1b" {
			return nil
		}
		values := parseAnswer(q, line)
		if len(values) == 0 {
			fmt.Fprintln(c.Err, "Invalid answer, please try again.")
			continue
		}
		if q.ConfirmSend {
			fmt.Fprintf(c.Err, `Type "yes" to send %q to Codex > `, values)
			if confirm, err := c.readAnswer(ctx, in); err != nil || ctx.Err() != nil || confirm != "yes" {
				return nil
			}
		}
		return values
	}
	return nil
}

// readAnswer reads a line that the terminal echoes after the prompt. The echo
// is not recorded, so the rows above can no longer be found.
func (c Client) readAnswer(ctx context.Context, in lineReader) (string, error) {
	line, err := in.ReadLine(ctx)
	if w, ok := c.Err.(*selectionWriter); ok {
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
