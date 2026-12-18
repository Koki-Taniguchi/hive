package terminal

import (
	"fmt"
	"io"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/activity"
)

func (c Client) activityMode() string {
	if c.Verbose {
		return "all"
	}
	switch c.Activity {
	case "all", "none", "final":
		return c.Activity
	}
	return "failures"
}

var kindNames = map[activity.Kind]string{
	activity.Command: "コマンド", activity.Edit: "ファイル変更", activity.Read: "読み取り", activity.Search: "検索",
	activity.MCP: "MCP", activity.Delegate: "委任", activity.Other: "ツール",
}
var stateNames = map[activity.State]string{
	activity.Running: "実行中", activity.Completed: "完了", activity.Failed: "失敗", activity.Declined: "拒否",
	activity.Interrupted: "中断", activity.Unknown: "結果不明",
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
	showDelegate := st.on && v.Kind == activity.Delegate && mode != "none" && mode != "final"
	if mode == "none" || mode == "final" || !showDelegate && mode == "failures" && (v.State == activity.Running || v.State == activity.Completed) {
		return
	}
	kind, state := kindNames[v.Kind], stateNames[v.State]
	if kind == "" || state == "" {
		return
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
		if c.Verbose && e.Input != "" {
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
		fmt.Fprintf(w, "  %s %s\n", st.dim(fmt.Sprintf("#%d │", v.Number)), st.yellow("詳細の一部を省略しました"))
	}
}

// toolTree draws a call as "● 種類(引数)", its output on a "│" gutter and
// its result as "⎿ 状態". A result that does not follow its own call
// repeats the call on one line, so interleaved calls are never mixed up.
func (c Client) toolTree(w io.Writer, e activity.Event, kind, state string, last *int) {
	st, v := c.style(), e.Item
	head := st.bold(kind)
	if (c.Verbose || v.Kind == activity.Delegate) && e.Input != "" {
		head += st.dim("(" + truncateCells(field(e.Input), 72) + ")")
	}
	var rows []string
	if c.Verbose && e.Output != "" {
		for row := range strings.SplitSeq(strings.TrimSuffix(e.Output, "\n"), "\n") {
			rows = append(rows, Safe(row))
		}
	}
	if c.Verbose && e.Truncated {
		rows = append(rows, st.yellow("詳細の一部を省略しました"))
	}
	open := last != nil && *last == v.Number
	if !open && (v.State == activity.Running || len(rows) > 0) {
		fmt.Fprintf(w, "%s %s\n", st.cyan("●"), head)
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
	if open {
		fmt.Fprintf(w, "  %s %s\n", st.dim("⎿"), result)
	} else {
		fmt.Fprintf(w, "%s %s  %s\n", st.tone(state)("●"), head, result)
	}
	if last != nil {
		*last = 0
	}
}

func (c Client) pastActivity(w io.Writer, log activity.Log, show bool) {
	if len(log.Items) == 0 {
		return
	}
	mode := c.activityMode()
	if show && mode == "failures" {
		fmt.Fprintf(w, "  作業 %d 件\n", len(log.Items))
	}
	for _, v := range log.Items {
		c.progress(w, activity.Event{Item: v})
	}
	if log.Limited && mode != "none" && mode != "final" {
		fmt.Fprintln(w, "  作業の記録は最初の 256 件までです")
	}
}
