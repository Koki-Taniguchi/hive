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
	c.progressWith(w, e, nil, nil)
}

// progressAt renders one tool event. On a styled terminal, last holds the
// number of the call whose line is the latest output, so its result hangs
// under it instead of repeating the call; nil never assumes adjacency.
func (c Client) progressAt(w io.Writer, e activity.Event, last *int) {
	c.progressWith(w, e, last, nil)
}

// progressWith also tracks which calls already printed their full input so a
// repeated heading for a parallel completion stays on one shortened line.
func (c Client) progressWith(w io.Writer, e activity.Event, last *int, seen map[int]bool) {
	c.progressWithTag(w, e, last, seen, "")
}

func (c Client) progressWithTag(w io.Writer, e activity.Event, last *int, seen map[int]bool, workerTag string) {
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
		kind = field(eventLabel(e))
		if activity.ServiceTool(e.Tool) {
			e.Input = ""
		}
	}
	if e.Subject != "" {
		e.Input = e.Subject
	}
	if st.on {
		c.toolTree(w, e, kind, state, last, seen, workerTag)
		return
	}
	if !e.Delta {
		var input []string
		if (c.Verbose || e.Subject != "") && e.Input != "" {
			input = inputLines(e.Input)
		}
		fmt.Fprintf(w, "  %s %s  %s", st.dim(fmt.Sprintf("#%d", v.Number)), kind, st.state(state))
		if v.ExitCode != nil {
			fmt.Fprintf(w, "  exit=%d", *v.ExitCode)
		}
		alreadyShown := seen != nil && seen[v.Number]
		if len(input) == 1 && input[0] != "" {
			fmt.Fprintf(w, "  %s", st.dim(field(input[0])))
		}
		fmt.Fprintln(w)
		if len(input) > 1 && !alreadyShown {
			if c.Interactive && v.Kind == activity.Command {
				writeToolInputRows(w, st, v.Kind, input, false)
			} else {
				for _, row := range input {
					fmt.Fprintf(w, "  %s %s %s\n", st.dim(fmt.Sprintf("#%d", v.Number)), st.dim("│"), row)
				}
			}
		}
		if seen != nil && len(input) > 0 {
			seen[v.Number] = true
		}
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

func (c Client) showToolInput(e activity.Event, kind string) bool {
	return (c.Verbose || c.Interactive || e.Subject != "" || e.Item.Kind == activity.Delegate) &&
		e.Input != "" && !strings.EqualFold(strings.TrimSpace(e.Input), kind) &&
		!(e.Item.Kind == activity.MCP && strings.HasSuffix(e.Tool, "__"+e.Input))
}

// inputLines splits a tool input into safe rows, dropping one trailing
// newline and any trailing CR per line while keeping indentation, tabs and
// blank lines intact.
func inputLines(raw string) []string {
	lines := strings.Split(strings.TrimSuffix(raw, "\n"), "\n")
	for i, line := range lines {
		lines[i] = Safe(strings.TrimSuffix(line, "\r"))
	}
	return lines
}

// toolHeading keeps a single-line input inline when the complete heading fits
// the terminal width. Otherwise, unless compact is true for a repeated heading
// whose full input was already printed, it omits the argument and returns the
// full input rows to print below (dropping result from the heading so
// the caller can place result on the ⎿ line below).
func (c Client) toolHeading(e activity.Event, kind, prefix, result, by string, compact bool) (string, []string) {
	st := c.style()
	showInput := c.showToolInput(e, kind)
	baseRemaining := c.width() - lineinput.VisibleWidth(prefix) - lineinput.VisibleWidth(kind)
	remaining := baseRemaining - lineinput.VisibleWidth(result)
	var rows []string
	var arg string
	if showInput {
		if compact {
			// Reserve space for at least one wide rune, an ellipsis and parentheses.
			if cost := lineinput.VisibleWidth(by); cost <= remaining && remaining-cost >= 5 {
				remaining -= cost
			} else {
				by = ""
			}
			if remaining > 2 {
				arg = truncateCells(field(strings.Join(inputLines(e.Input), "\n")), remaining-2)
			}
		} else {
			lines := inputLines(e.Input)
			inline := ""
			if len(lines) == 1 {
				inline = field(lines[0])
			}
			if len(lines) == 1 && inline != "" && lineinput.VisibleWidth(by)+2+lineinput.VisibleWidth(inline) <= remaining {
				arg = inline
			} else {
				rows = lines
				result = ""
				if lineinput.VisibleWidth(by) > baseRemaining {
					by = ""
				}
			}
		}
	} else if lineinput.VisibleWidth(by) > remaining {
		by = ""
	}
	head := st.bold(kind)
	if arg != "" {
		head += st.dim("(" + arg + ")")
	}
	if e.Parent != 0 {
		return prefix + by + head + result, rows
	}
	return prefix + head + result + by, rows
}

// writeToolInputRows writes expanded tool input lines. Commands are printed
// without a gutter prefix so multi-line and soft-wrapped scripts can be copied
// cleanly with their original indentation, blank lines, and literal box chars.
func writeToolInputRows(w io.Writer, st style, kind activity.Kind, rows []string, nested bool) {
	var prefix string
	if kind != activity.Command {
		prefix = "  " + st.dim("│") + " "
		if nested {
			prefix += " " + st.dim("│") + " "
		}
	}
	for _, row := range rows {
		fmt.Fprintln(w, prefix+row)
	}
}

// toolTree draws a call as "● Kind(arg) · agent", its output on a "│" gutter
// and its result as "⎿ state". Nested subagent tool events (e.Parent != 0) are
// rendered as indented "├─" tree branches under their parent delegation.
func (c Client) toolTree(w io.Writer, e activity.Event, kind, state string, last *int, seen map[int]bool, workerTag string) {
	st, v := c.style(), e.Item
	if e.Parent != 0 {
		c.nestedToolTree(w, e, kind, state, last, seen, workerTag)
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
	alreadyShown := seen != nil && seen[v.Number]
	if !open && (v.State == activity.Running || len(rows) > 0) {
		head, inputRows := c.toolHeading(e, kind, st.tone(state)("●")+" ", "", by, alreadyShown)
		fmt.Fprintln(w, head)
		writeToolInputRows(w, st, v.Kind, inputRows, false)
		if seen != nil && c.showToolInput(e, kind) {
			seen[v.Number] = true
		}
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
		if msg := failureReason(e); msg != "" {
			result += st.dim(" — ") + st.red(msg)
		}
	} else if !c.Verbose && e.Output != "" && (v.Kind == activity.Delegate || e.Tool == "merge_agent") {
		if strings.Contains(e.Output, "out of scope") {
			result += st.dim(" · ") + st.yellow(field(e.Output))
		} else {
			result += st.dim(" · " + field(e.Output))
		}
	}
	if workerTag != "" {
		result += " " + workerTag
	}
	if open {
		fmt.Fprintf(w, "  %s %s\n", st.dim("⎿"), result)
	} else {
		head, inputRows := c.toolHeading(e, kind, st.tone(state)("●")+" ", "  "+result, by, alreadyShown)
		fmt.Fprintln(w, head)
		if len(inputRows) > 0 {
			writeToolInputRows(w, st, v.Kind, inputRows, false)
			fmt.Fprintf(w, "  %s %s\n", st.dim("⎿"), result)
		}
		if seen != nil && c.showToolInput(e, kind) {
			seen[v.Number] = true
		}
	}
	if last != nil {
		*last = 0
	}
}

func (c Client) nestedToolTree(w io.Writer, e activity.Event, kind, state string, last *int, seen map[int]bool, workerTag string) {
	st, v := c.style(), e.Item
	sameParent := last != nil && (*last == e.Parent || *last/1000 == e.Parent)
	prefix := "  " + st.dim("├─") + " "
	var by string
	if !sameParent && e.Agent != "" {
		by = st.provider(field(shortTarget(e.Agent))) + st.dim(" · ")
	}
	alreadyShown := seen != nil && seen[v.Number]
	writeInput := func(rows []string) {
		writeToolInputRows(w, st, v.Kind, rows, true)
	}
	tagSuffix := ""
	if workerTag != "" {
		tagSuffix = "  " + workerTag
	}
	if v.State == activity.Running {
		head, inputRows := c.toolHeading(e, kind, prefix+st.cyan("●")+" ", "", by, alreadyShown)
		fmt.Fprintln(w, head+tagSuffix)
		writeInput(inputRows)
		if seen != nil && c.showToolInput(e, kind) {
			seen[v.Number] = true
		}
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
		if msg := failureReason(e); msg != "" {
			result += st.dim(" — ") + st.red(msg)
		}
	} else if !c.Verbose && e.Output != "" && e.Tool == "merge_agent" {
		result += st.dim(" · " + field(e.Output))
	}
	hasDiff := (c.Verbose || c.Interactive && st.on) && v.Kind == activity.Edit && e.Output != ""
	if last != nil && *last == v.Number {
		if hasDiff {
			c.writeNestedDiff(w, st, e.Output)
		}
		fmt.Fprintf(w, "  %s  %s %s\n", st.dim("│"), st.dim("⎿"), result)
	} else {
		head, inputRows := c.toolHeading(e, kind, prefix+st.tone(state)("●")+" ", "  "+result, by, alreadyShown)
		fmt.Fprintln(w, head+tagSuffix)
		if len(inputRows) > 0 {
			writeInput(inputRows)
			if hasDiff {
				c.writeNestedDiff(w, st, e.Output)
			}
			fmt.Fprintf(w, "  %s  %s %s\n", st.dim("│"), st.dim("⎿"), result)
		} else if hasDiff {
			c.writeNestedDiff(w, st, e.Output)
		}
		if seen != nil && c.showToolInput(e, kind) {
			seen[v.Number] = true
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

// isAnonymousHistoryItem identifies calls that legacyActivity may collapse.
// Stored commands with no derived subject remain anonymous even when Tool is
// set (e.g. "Bash"), unless a full script is being displayed for them.
func isAnonymousHistoryItem(v activity.Item, h activity.Heading, script string) bool {
	if script != "" {
		return false
	}
	if v.Kind == activity.Command {
		return h.Subject == ""
	}
	return h == (activity.Heading{})
}

func (c Client) pastActivity(w io.Writer, log activity.Log, show bool) {
	mode := c.activityMode()
	if mode == "none" || mode == "final" {
		return
	}
	showThoughts := show && mode == "all" && !c.HideThinking && len(log.Thoughts) > 0
	if len(log.Items) == 0 && !showThoughts && !(show && log.Clipped) {
		return
	}
	if show && mode == "failures" && len(log.Items) > 0 {
		fmt.Fprintf(w, "  %d tool calls\n", len(log.Items))
	}
	st := c.style()
	var thoughts *thoughtPrinter
	if showThoughts {
		thoughts = newThoughtPrinter(w, st, "", c.width, true)
	}
	ti := 0
	emitThoughts := func(until func(after int) bool) {
		if !showThoughts {
			return
		}
		for ti < len(log.Thoughts) && until(log.Thoughts[ti].After) {
			v := log.Thoughts[ti]
			ti++
			thoughts.separate()
			switch {
			case st.on && v.Narration:
				thoughts.narrate(v.Text, nil)
			case st.on:
				thoughts.write(v.Text, nil)
				thoughts.flush(nil)
			case v.Narration:
				writePlainThought(w, "progress", v.Text)
			default:
				writePlainThought(w, "thinking", v.Text)
			}
		}
	}
	emitThoughts(func(after int) bool { return after <= 0 })
	var scripts map[int]string
	if show {
		scripts = log.Scripts
	}
	for i := 0; i < len(log.Items); {
		v := log.Items[i]
		h := log.Headings[v.Number]
		script := scripts[v.Number]
		if !c.Verbose && mode == "all" && isAnonymousHistoryItem(v, h, script) {
			nextThought := 0
			if showThoughts && ti < len(log.Thoughts) {
				nextThought = log.Thoughts[ti].After
			}
			if n := c.legacyActivity(w, log.Items[i:], log.Headings, scripts, nextThought); n > 0 {
				thoughts.resetBlock()
				i += n
				emitThoughts(func(after int) bool { return i >= len(log.Items) || after < log.Items[i].Number })
				continue
			}
		}
		e := activity.Event{Item: v, Tool: h.Tool, Subject: h.Subject}
		if script != "" {
			e.Subject = script
		}
		if len(log.Items) > 1 && h == (activity.Heading{}) && script == "" && st.on && v.State != activity.Completed && kindNames[v.Kind] != "" {
			e.Tool = fmt.Sprintf("#%d %s", v.Number, kindNames[v.Kind])
		}
		c.progress(w, e)
		thoughts.resetBlock()
		i++
		emitThoughts(func(after int) bool { return i >= len(log.Items) || after < log.Items[i].Number })
	}
	emitThoughts(func(int) bool { return true })
	if log.Limited {
		fmt.Fprintln(w, "  showing first 256 tool calls")
	}
	if show && log.Clipped {
		fmt.Fprintln(w, "  history text limit reached; later scripts or reasoning are cut")
	}
}

// Older turns have no safe titles. Collapse only consecutive anonymous
// successes, retaining the order and exit codes of failures between them.
func (c Client) legacyActivity(w io.Writer, items []activity.Item, headings map[int]activity.Heading, scripts map[int]string, nextThoughtAfter int) int {
	counts := make(map[activity.Kind]int)
	var order []activity.Kind
	n := 0
	for k, v := range items {
		if v.State != activity.Completed || !isAnonymousHistoryItem(v, headings[v.Number], scripts[v.Number]) || kindNames[v.Kind] == "" || v.ExitCode != nil && *v.ExitCode != 0 {
			break
		}
		if counts[v.Kind] == 0 {
			order = append(order, v.Kind)
		}
		counts[v.Kind]++
		n++
		if nextThoughtAfter > 0 && k+1 < len(items) && nextThoughtAfter < items[k+1].Number {
			break
		}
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

// failureReason heads the result of a failed tool. The output of a command can
// be anything and that of an edit is a diff, but other tools only report why
// they failed.
func failureReason(e activity.Event) string {
	msg := extractErrorSummary(e.Output)
	if msg == "" && e.Item.Kind != activity.Command && e.Item.Kind != activity.Edit {
		first, _, _ := strings.Cut(strings.TrimSpace(e.Output), "\n")
		msg = truncateCells(field(first), 96)
	}
	return msg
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
