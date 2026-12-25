package terminal

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
)

// An approval consumes exactly one line. End of input or a cancelled
// interaction must never release a command, even if a partial answer exists.
func (c Client) review(ctx context.Context, in lineReader, a agent.Approval) agent.Decision {
	dec, _ := c.reviewWithSession(ctx, in, a)
	return dec
}

func (c Client) reviewWithSession(ctx context.Context, in lineReader, a agent.Approval) (agent.Decision, bool) {
	if ctx.Err() != nil {
		return agent.Decision{}, false
	}

	st := c.style()
	if st.on {
		c.approvalCard(a)
	} else {
		fmt.Fprintf(c.Err, "\n%s\n%q\n", st.boldYellow(fmt.Sprintf("[Approval required %s]", field(a.Run))), a.Action)
		if a.Action == agent.FileChangeAction {
			for row := range strings.SplitSeq(a.Details, "\n") {
				fmt.Fprintf(c.Err, "%s %s\n", st.dim("│"), st.diffLine(row))
			}
		} else {
			fmt.Fprintf(c.Err, "%q\n", a.Details)
		}
		for _, row := range approvalNotes(a) {
			fmt.Fprintln(c.Err, row)
		}
	}
	if dec, always, ok := c.reviewOverlay(ctx, in, a); ok {
		return dec, always
	}
	if a.Feedback {
		fmt.Fprintln(c.Err, st.dim(`Enter "no" or blank to deny; any other text is sent as feedback.`))
	}
	wait, cancel := approvalWait(ctx, a)
	defer cancel()
	line, err := c.readAnswer(wait, in, st.boldYellow(`Type "yes" to allow once > `))
	if ctx.Err() == nil && wait.Err() != nil {
		fmt.Fprintln(c.Err)
		return c.denyUnanswered("", a), false
	}
	if err != nil || ctx.Err() != nil {
		return agent.Decision{}, false
	}
	if line == "yes" {
		return agent.Decision{Allow: true}, false
	}
	if line == "always" {
		return agent.Decision{Allow: true}, true
	}
	if !a.Feedback || line == "no" {
		return agent.Decision{}, false
	}
	return a.Check(agent.Decision{Message: line}), false
}

func approvalWait(ctx context.Context, a agent.Approval) (context.Context, context.CancelFunc) {
	if a.Timeout <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, a.Timeout)
}

// denyUnanswered lets the agent go on when nobody is there to answer.
func (c Client) denyUnanswered(hang string, a agent.Approval) agent.Decision {
	wait := formatWait(a.Timeout)
	fmt.Fprintln(c.Err, hang+c.style().red("✗ Denied: no answer in "+wait))
	return a.Check(agent.Decision{Message: "Denied automatically because the user did not answer in " + wait + ". Leave this action undone, continue with the rest of the task, and tell the user about it at the end."})
}

func formatWait(d time.Duration) string {
	return fmt.Sprintf("%.0f minutes", d.Minutes())
}

// approvalNotes says why the CLI asks and what happens without an answer.
func approvalNotes(a agent.Approval) []string {
	var rows []string
	if a.Reason != "" {
		rows = append(rows, "reason: "+field(a.Reason))
	}
	if a.Timeout > 0 {
		rows = append(rows, "denied automatically if not answered in "+formatWait(a.Timeout))
	}
	return rows
}

// approvalCard names the tool and its main argument on one line and lists
// every other parameter below: an approval must never hide what it releases.
func (c Client) approvalCard(a agent.Approval) {
	st := c.style()
	action := a.Action
	childOrigin := ""
	if prefix, inner, ok := strings.Cut(action, " / "); ok {
		action = inner
		if rest, ok2 := strings.CutPrefix(prefix, "delegate_task "); ok2 {
			target, _, _ := strings.Cut(rest, " [")
			childOrigin = "child " + strings.TrimSpace(target)
		} else {
			childOrigin = strings.TrimSpace(prefix)
		}
	}
	origin, tool, ok := strings.Cut(action, " ")
	if !ok {
		origin, tool = "", action
	}
	name, arg, rows := field(toolLabel(tool)), "", []string(nil)
	switch action {
	case agent.FileChangeAction:
		name = "Edit"
		for row := range strings.SplitSeq(a.Details, "\n") {
			rows = append(rows, st.diffLine(row))
		}
	case "codex command":
		name = "Command"
		dir, command, _ := strings.Cut(a.Details, "\n")
		if strings.Contains(command, "\n") {
			for row := range strings.SplitSeq(command, "\n") {
				rows = append(rows, Safe(row))
			}
		} else {
			arg = field(command)
		}
		rows = append(rows, st.dim("cwd ")+field(dir))
	default:
		arg, rows = toolInput(a.Details, st)
	}
	head := st.bold(name)
	if arg != "" {
		head += "(" + arg + ")"
	}
	note := "approval required"
	if childOrigin != "" {
		note += " · " + field(childOrigin)
	} else if origin != "" {
		note += " · " + field(origin)
	}
	fmt.Fprintf(c.Err, "\n%s %s  %s\n", st.yellow("●"), head, st.dim(note))
	for _, row := range rows {
		fmt.Fprintf(c.Err, "  %s %s\n", st.dim("│"), row)
	}
	for _, row := range approvalNotes(a) {
		fmt.Fprintf(c.Err, "  %s %s\n", st.dim("│"), st.yellow(row))
	}
}

// toolLabel spells a provider tool name the way it reads: "WebSearch" as
// "Web Search" and "mcp__server__tool" as "server · tool (MCP)".
func toolLabel(tool string) string {
	if rest, ok := strings.CutPrefix(tool, "mcp__"); ok {
		server, name, _ := strings.Cut(rest, "__")
		return server + " · " + name + " (MCP)"
	}
	var b strings.Builder
	prev := ' '
	for _, r := range tool {
		if unicode.IsUpper(r) && unicode.IsLower(prev) {
			b.WriteRune(' ')
		}
		b.WriteRune(r)
		prev = r
	}
	return b.String()
}

// eventLabel shows a call to a connected service as "Drive: search".
func eventLabel(e activity.Event) string {
	if activity.ServiceTool(e.Tool) && e.Input != "" {
		return field(e.Input)
	}
	return toolLabel(e.Tool)
}

// Keys a reader looks for first; the first single-line one heads the card.
var primaryKeys = []string{"command", "file_path", "notebook_path", "path", "url", "pattern", "query"}

// toolInput splits a JSON object into its main argument and one row per
// remaining field, in key order. Anything else is shown line by line.
func toolInput(details string, st style) (string, []string) {
	var fields map[string]json.RawMessage
	if details == "" {
		return "", nil
	}
	if json.Unmarshal([]byte(details), &fields) != nil || fields == nil {
		var rows []string
		for row := range strings.SplitSeq(details, "\n") {
			rows = append(rows, Safe(row))
		}
		return "", rows
	}
	text := func(raw json.RawMessage) (string, bool) {
		var s string
		return s, json.Unmarshal(raw, &s) == nil
	}
	var arg, main string
	for _, key := range primaryKeys {
		if s, ok := text(fields[key]); ok && s != "" && !strings.Contains(s, "\n") {
			arg, main = field(s), key
			break
		}
	}
	keys := make([]string, 0, len(fields))
	for key := range fields {
		if key != main {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	var rows []string
	for _, key := range keys {
		label := st.dim(field(key) + ":")
		s, ok := text(fields[key])
		if !ok {
			var b bytes.Buffer
			_ = json.Compact(&b, fields[key])
			rows = append(rows, label+" "+field(b.String()))
			continue
		}
		if !strings.Contains(s, "\n") {
			rows = append(rows, label+" "+field(s))
			continue
		}
		rows = append(rows, label)
		for row := range strings.SplitSeq(s, "\n") {
			rows = append(rows, "  "+Safe(row))
		}
	}
	return arg, rows
}
