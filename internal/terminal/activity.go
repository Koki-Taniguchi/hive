package terminal

import (
	"fmt"
	"io"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
)

func (c Client) activityMode() string {
	if c.Verbose {
		return "all"
	}
	switch c.Activity {
	case "all", "none", "final", "failures":
		return c.Activity
	}
	if c.Interactive && c.ANSI && !c.NoColor {
		return "all"
	}
	return "failures"
}

var kindNames = map[activity.Kind]string{
	activity.Command: "Command", activity.Edit: "Edit", activity.Read: "Read", activity.Search: "Search",
	activity.MCP: "MCP", activity.Delegate: "Delegate", activity.Other: "Tool",
}

func phaseVerb(k activity.Kind) string {
	switch k {
	case activity.Command:
		return "Running command"
	case activity.Read:
		return "Reading"
	case activity.Edit:
		return "Editing"
	case activity.Search:
		return "Searching"
	case activity.MCP:
		return "Calling MCP"
	case activity.Delegate:
		return "Delegating"
	default:
		return "Working"
	}
}

var stateNames = map[activity.State]string{
	activity.Running: "running", activity.Completed: "done", activity.Failed: "failed", activity.Declined: "declined",
	activity.Interrupted: "interrupted", activity.Unknown: "unknown",
}

func (c Client) progress(w io.Writer, e activity.Event) {
	c.progressAt(w, e, nil)
}

// progressAt renders one tool event. On a styled terminal, last holds the
// number of the call whose line is the latest output, so its result hangs
// under it instead of repeating the call; nil never assumes adjacency.
func (c Client) progressAt(w io.Writer, e activity.Event, last *int) {
	mode := c.activityMode()
	v := e.Item
	st := c.style()
	showDelegate := st.on && (v.Kind == activity.Delegate || e.Parent != 0) && mode != "none" && mode != "final"
	if mode == "none" || mode == "final" || !showDelegate && mode == "failures" && (v.State == activity.Running || v.State == activity.Completed) {
		return
	}
	kind, state := kindNames[v.Kind], stateNames[v.State]
	if kind == "" || state == "" {
		return
	}
	if e.Tool != "" {
		kind = field(toolLabel(e.Tool))
	}
	if e.Subject != "" {
		e.Input = e.Subject
	}
	if st.on {
		c.toolTree(w, e, kind, state, last)
		return
	}
	if !e.Delta {
		fmt.Fprintf(w, "  %s %s  %s", st.dim(fmt.Sprintf("#%d", v.Number)), kind, st.state(state))
		if v.ExitCode != nil {
			fmt.Fprintf(w, "  exit=%d", *v.ExitCode)
		}
		if (c.Verbose || e.Subject != "") && e.Input != "" {
			fmt.Fprintf(w, "  %s", st.dim(field(e.Input)))
		}
		fmt.Fprintln(w)
	}
	if !c.Verbose {
		return
	}
	if e.Output != "" {
		for row := range strings.SplitSeq(strings.TrimSuffix(e.Output, "\n"), "\n") {
			fmt.Fprintf(w, "  %s %s %s\n", st.dim(fmt.Sprintf("#%d", v.Number)), st.dim("│"), Safe(row))
		}
	}
	if e.Truncated {
		fmt.Fprintf(w, "  %s %s\n", st.dim(fmt.Sprintf("#%d │", v.Number)), st.yellow("output truncated"))
	}
}

// toolHeading gives the tool name and result priority over optional arguments.
// Keep the closing parenthesis visible even in narrow splits.
func (c Client) toolHeading(e activity.Event, kind, prefix, result, by string) string {
	st := c.style()
	remaining := c.width() - lineinput.VisibleWidth(prefix) - lineinput.VisibleWidth(kind) - lineinput.VisibleWidth(result)
	showInput := (c.Verbose || c.Interactive || e.Subject != "" || e.Item.Kind == activity.Delegate) &&
		e.Input != "" && !strings.EqualFold(strings.TrimSpace(e.Input), kind) &&
		!(e.Item.Kind == activity.MCP && strings.HasSuffix(e.Tool, "__"+e.Input))
	// Reserve space for at least one wide rune, an ellipsis and parentheses.
	if cost := lineinput.VisibleWidth(by); cost <= remaining && (!showInput || remaining-cost >= 5) {
		remaining -= cost
	} else {
		by = ""
	}
	head := st.bold(kind)
	if showInput && remaining > 2 {
		head += st.dim("(" + truncateCells(field(e.Input), remaining-2) + ")")
	}
	if e.Parent != 0 {
		return prefix + by + head + result
	}
	return prefix + head + result + by
}

// toolTree draws a call as "● Kind(arg) · agent", its output on a "│" gutter
// and its result as "⎿ state". Nested subagent tool events (e.Parent != 0) are
// rendered as indented "├─" tree branches under their parent delegation.
func (c Client) toolTree(w io.Writer, e activity.Event, kind, state string, last *int) {
	st, v := c.style(), e.Item
	if e.Parent != 0 {
		c.nestedToolTree(w, e, kind, state, last)
		return
	}
	var by string
	if e.Agent != "" {
		by = st.dim(" · " + field(shortTarget(e.Agent)))
	}
	const maxInlineDiffLines = 16
	var rows []string
	var clippedDiff int
	if (c.Verbose || c.Interactive && st.on) && v.Kind == activity.Edit && e.Output != "" {
		all := strings.Split(strings.TrimSuffix(e.Output, "\n"), "\n")
		limit := len(all)
		if !c.Verbose && limit > maxInlineDiffLines {
			clippedDiff = limit - maxInlineDiffLines
			limit = maxInlineDiffLines
		}
		for _, row := range all[:limit] {
			rows = append(rows, st.diffLine(row))
		}
		if clippedDiff > 0 {
			rows = append(rows, st.dim(fmt.Sprintf("… (+%d lines · /diff for full)", clippedDiff)))
		}
	} else if c.Verbose && e.Output != "" {
		for row := range strings.SplitSeq(strings.TrimSuffix(e.Output, "\n"), "\n") {
			rows = append(rows, Safe(row))
		}
	}
	if c.Verbose && e.Truncated {
		rows = append(rows, st.yellow("output truncated"))
	}
	open := last != nil && (*last == v.Number || (v.Kind == activity.Delegate && *last/1000 == v.Number))
	if !open && (v.State == activity.Running || len(rows) > 0) {
		fmt.Fprintln(w, c.toolHeading(e, kind, st.cyan("●")+" ", "", by))
		open = true
	}
	for _, row := range rows {
		fmt.Fprintf(w, "  %s %s\n", st.dim("│"), row)
	}
	if v.State == activity.Running {
		if last != nil {
			*last = v.Number
		}
		return
	}
	result := st.state(state)
	if v.ExitCode != nil && *v.ExitCode != 0 {
		result += st.dim(fmt.Sprintf(" · exit %d", *v.ExitCode))
	}
	if v.State == activity.Failed && !c.Verbose && e.Output != "" {
		if msg := extractErrorSummary(e.Output); msg != "" {
			result += st.dim(" — ") + st.red(msg)
		}
	}
	if open {
		fmt.Fprintf(w, "  %s %s\n", st.dim("⎿"), result)
	} else {
		fmt.Fprintln(w, c.toolHeading(e, kind, st.tone(state)("●")+" ", "  "+result, by))
	}
	if last != nil {
		*last = 0
	}
}

func (c Client) nestedToolTree(w io.Writer, e activity.Event, kind, state string, last *int) {
	st, v := c.style(), e.Item
	sameParent := last != nil && (*last == e.Parent || *last/1000 == e.Parent)
	prefix := "  " + st.dim("├─") + " "
	var by string
	if !sameParent && e.Agent != "" {
		by = st.provider(field(shortTarget(e.Agent))) + st.dim(" · ")
	}
	if v.State == activity.Running {
		fmt.Fprintln(w, c.toolHeading(e, kind, prefix+st.cyan("●")+" ", "", by))
		if last != nil {
			*last = v.Number
		}
		return
	}
	result := st.state(state)
	if v.ExitCode != nil && *v.ExitCode != 0 {
		result += st.dim(fmt.Sprintf(" · exit %d", *v.ExitCode))
	}
	if v.State == activity.Failed && !c.Verbose && e.Output != "" {
		if msg := extractErrorSummary(e.Output); msg != "" {
			result += st.dim(" — ") + st.red(msg)
		}
	}
	if last != nil && *last == v.Number {
		if (c.Verbose || c.Interactive && st.on) && v.Kind == activity.Edit && e.Output != "" {
			c.writeNestedDiff(w, st, e.Output)
		}
		fmt.Fprintf(w, "  %s  %s %s\n", st.dim("│"), st.dim("⎿"), result)
	} else {
		fmt.Fprintln(w, c.toolHeading(e, kind, prefix+st.tone(state)("●")+" ", "  "+result, by))
		if (c.Verbose || c.Interactive && st.on) && v.Kind == activity.Edit && e.Output != "" {
			c.writeNestedDiff(w, st, e.Output)
		}
	}
	if last != nil {
		*last = e.Parent
	}
}

func (c Client) writeNestedDiff(w io.Writer, st style, raw string) {
	const maxNestedDiffLines = 12
	all := strings.Split(strings.TrimSuffix(raw, "\n"), "\n")
	limit := len(all)
	clipped := 0
	if !c.Verbose && limit > maxNestedDiffLines {
		clipped = limit - maxNestedDiffLines
		limit = maxNestedDiffLines
	}
	for _, row := range all[:limit] {
		fmt.Fprintf(w, "  %s  %s %s\n", st.dim("│"), st.dim("│"), st.diffLine(row))
	}
	if clipped > 0 {
		fmt.Fprintf(w, "  %s  %s %s\n", st.dim("│"), st.dim("│"), st.dim(fmt.Sprintf("… (+%d lines · /diff for full)", clipped)))
	}
}

func (c Client) pastActivity(w io.Writer, log activity.Log, show bool) {
	if len(log.Items) == 0 {
		return
	}
	mode := c.activityMode()
	if show && mode == "failures" {
		fmt.Fprintf(w, "  %d tool calls\n", len(log.Items))
	}
	for i := 0; i < len(log.Items); {
		v := log.Items[i]
		h := log.Headings[v.Number]
		if !c.Verbose && mode == "all" && h == (activity.Heading{}) {
			if n := c.legacyActivity(w, log.Items[i:], log.Headings); n > 0 {
				i += n
				continue
			}
		}
		e := activity.Event{Item: v, Tool: h.Tool, Subject: h.Subject}
		if len(log.Items) > 1 && h == (activity.Heading{}) && c.style().on && v.State != activity.Completed && kindNames[v.Kind] != "" {
			e.Tool = fmt.Sprintf("#%d %s", v.Number, kindNames[v.Kind])
		}
		c.progress(w, e)
		i++
	}
	if log.Limited && mode != "none" && mode != "final" {
		fmt.Fprintln(w, "  showing first 256 tool calls")
	}
}

// Older turns have no safe titles. Collapse only consecutive anonymous
// successes, retaining the order and exit codes of failures between them.
func (c Client) legacyActivity(w io.Writer, items []activity.Item, headings map[int]activity.Heading) int {
	counts := make(map[activity.Kind]int)
	var order []activity.Kind
	n := 0
	for _, v := range items {
		if v.State != activity.Completed || headings[v.Number] != (activity.Heading{}) || kindNames[v.Kind] == "" || v.ExitCode != nil && *v.ExitCode != 0 {
			break
		}
		if counts[v.Kind] == 0 {
			order = append(order, v.Kind)
		}
		counts[v.Kind]++
		n++
	}
	if n < 2 {
		return 0
	}
	var labels []string
	for _, k := range order {
		labels = append(labels, fmt.Sprintf("%s ×%d", kindNames[k], counts[k]))
	}
	st := c.style()
	fmt.Fprintf(w, "%s %s  %s\n", st.dim(fmt.Sprintf("#%d–%d", items[0].Number, items[n-1].Number)), strings.Join(labels, " · "), st.state("done"))
	return n
}

func extractErrorSummary(raw string) string {
	for line := range strings.SplitSeq(raw, "\n") {
		s := strings.TrimSpace(line)
		if s == "" {
			continue
		}
		lower := strings.ToLower(s)
		for _, kw := range []string{"permission denied", "operation not permitted", "read-only", "command not found", "no such file", "fatal:", "error:", "cannot "} {
			if strings.Contains(lower, kw) {
				return truncateCells(field(s), 96)
			}
		}
	}
	return ""
}
