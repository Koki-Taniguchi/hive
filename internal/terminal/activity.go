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
	mode := c.activityMode()
	v := e.Item
	if mode == "none" || mode == "final" || mode == "failures" && (v.State == activity.Running || v.State == activity.Completed) {
		return
	}
	kind, state := kindNames[v.Kind], stateNames[v.State]
	if kind == "" || state == "" {
		return
	}
	st := c.style()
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
