package terminal

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// Safe avoids terminal control sequences, including a split OSC or CSI.
func Safe(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return '�'
		}
		return r
	}, s)
}
func field(s string) string {
	return strings.NewReplacer("\t", "\\t", "\n", "\\n").Replace(Safe(s))
}

func (c Client) call(ctx context.Context, q host.Request, machine bool, interactive *host.Events) (host.Response, error) {
	var h host.Events
	var streamed strings.Builder
	var progress bool
	var spin *spinner
	var md *markdownStream
	// The call whose line is the latest output, so its result can hang under it.
	var last int
	titleLabel := q.Thread
	if titleLabel == "" {
		titleLabel = q.Submit.Thread
	}
	if !machine {
		st := c.style()
		md = newMarkdownStream(c.Out, st, c.width())
		waiting := q.Op == host.Send && !q.Detach || q.Op == host.Follow
		if waiting {
			setWindowTitle(c.Err, c.ANSI, "実行中", titleLabel)
			spin = startSpinner(c.Err, st, c.ANSI, "", 0)
			defer spin.stop()
		}
		if interactive != nil {
			if interactive.Confirm != nil {
				h.Confirm = func(ctx context.Context, a agent.Approval) agent.Decision {
					spin.pause()
					last = 0
					setWindowTitle(c.Err, c.ANSI, "承認待ち", titleLabel)
					d := interactive.Confirm(ctx, a)
					setWindowTitle(c.Err, c.ANSI, "実行中", titleLabel)
					spin.resume("処理中")
					return d
				}
			}
			if interactive.Input != nil {
				h.Input = func(ctx context.Context, q agent.Question) []string {
					spin.pause()
					last = 0
					setWindowTitle(c.Err, c.ANSI, "回答待ち", titleLabel)
					ans := interactive.Input(ctx, q)
					setWindowTitle(c.Err, c.ANSI, "実行中", titleLabel)
					spin.resume("処理中")
					return ans
				}
			}
			if q.Op == host.Send && !q.Submit.Plan && !q.Detach && agent.Targets(q.Submit.Text) != "" {
				q.Submit.Delegate = true
			}
		}
		h.Started = func(thread, key string) {
			spin.pause()
			// A styled terminal shows the spinner instead; IDs stay in /status.
			if !st.on {
				fmt.Fprintf(c.Err, "%s %s  %s\n", st.dim("["+field(thread)+"]"), st.cyan("開始"), st.dim("request="+field(key)))
			}
			spin.resume("思考中")
		}
		if mode := c.activityMode(); mode != "none" && mode != "final" {
			h.Details = c.Verbose && q.Op == host.Send && !q.Detach
			var activeAgents int
			h.Activity = func(e activity.Event) {
				spin.pause()
				progress = true
				c.progressAt(c.Err, e, &last)
				if e.Item.Kind == activity.Delegate {
					if e.Item.State == activity.Running {
						activeAgents++
					} else if activeAgents > 0 {
						activeAgents--
					}
				}
				switch {
				case activeAgents == 1:
					spin.setDetail("1 agent")
					spin.resume("")
				case activeAgents > 1:
					spin.setDetail(fmt.Sprintf("%d agents", activeAgents))
					spin.resume("")
				case e.Item.State == activity.Running:
					spin.setDetail(kindNames[e.Item.Kind])
					spin.resume("")
				default:
					spin.setDetail("")
				}
			}
		}
		if c.activityMode() != "final" {
			h.Text = func(text string) {
				spin.pause()
				last = 0
				spin.addOutputBytes(len(text))
				streamed.WriteString(text)
				md.Write(text)
			}
		}
	}
	r, err := c.API.Call(ctx, q, h)
	spin.stop()
	if streamed.Len() != 0 {
		md.Flush()
	}
	if err != nil {
		if !machine && (q.Op == host.Send && !q.Detach || q.Op == host.Follow) {
			setWindowTitle(c.Err, c.ANSI, "エラー", titleLabel)
		}
		return r, err
	}
	if !machine && (q.Op == host.Send && !q.Detach || q.Op == host.Follow) {
		setWindowTitle(c.Err, c.ANSI, "待機", titleLabel)
	}
	if !responseMatches(q, r) {
		return host.Response{}, usecase.ErrChanged
	}
	if machine {
		return r, json.NewEncoder(c.Out).Encode(payload(q.Op, r))
	}
	if r.Outcome != nil {
		log := r.Outcome.Turn.Reply.Activity
		if !progress {
			c.pastActivity(c.Err, log, false)
		} else if log.Limited {
			fmt.Fprintln(c.Err, "  作業の記録は最初の 256 件までです")
		}
	}
	c.render(q.Op, r, streamed.String())
	return r, nil
}

func payload(op host.Op, r host.Response) any {
	switch op {
	case host.Models:
		return r.Models
	case host.Compact:
		return map[string]int{"compacted": r.Compacted}
	case host.Inspect:
		return map[string]string{"output": r.Output}
	case host.Steer:
		return r.Steered
	case host.Status:
		return r.Status
	case host.Enqueue:
		return r.Enqueued
	case host.Queue:
		return r.Queue
	case host.Send, host.Follow:
		if r.Accepted != nil {
			return r
		}
		return r.Outcome
	case host.List:
		if r.Threads == nil {
			return []domain.Thread{}
		}
		return r.Threads
	case host.Show, host.Context:
		return r.Timeline
	case host.Notes:
		return r.Memory
	case host.Usage:
		if r.Report != nil {
			return r.Report
		}
		if r.Usage == nil {
			return []usecase.Observation{}
		}
		return r.Usage
	}
	return map[string]bool{"ok": true}
}

func target(v policy.Target) string {
	if v.Model == "" {
		return field(v.Provider)
	}
	return field(v.Provider) + "/" + field(v.Model)
}

func (c Client) render(op host.Op, r host.Response, streamed string) {
	w := c.Out
	st := c.style()
	switch op {
	case host.Models:
		renderModels(w, *r.Models)
	case host.Inspect:
		if r.Output != "" {
			fmt.Fprintln(w, st.diffText(r.Output))
		}
	case host.Steer:
		v := r.Steered
		fmt.Fprintf(w, "[%s] request=%s  steer=%s  %s\n", field(v.Thread), field(v.Run), field(v.Key), field(string(v.Delivery)))
	case host.Status:
		renderStatusStyled(w, r.Status, time.Now(), st)
	case host.Enqueue:
		v := r.Enqueued
		label := "キューに登録"
		switch {
		case !v.Waiting:
			label = "受理済み"
		case v.Paused:
			label = "保留中"
		case v.Replayed:
			label = "登録済み"
		}
		fmt.Fprintf(w, "[%s] %s  request=%s\n", field(v.Thread), st.cyan(label), field(v.Key))
	case host.Queue:
		renderQueue(w, r.Queue)
	case host.List:
		renderThreadsStyled(w, r.Threads, st)
	case host.Send, host.Follow:
		if r.Accepted != nil {
			fmt.Fprintf(w, "[%s] %s  request=%s\n", field(r.Accepted.Thread), st.cyan("受理"), field(r.Accepted.Key))
			return
		}
		c.renderTurn(r.Outcome, streamed)
	case host.Show, host.Context:
		c.renderTimeline(op, r.Timeline, r.Pending)
	case host.Notes:
		renderNotes(w, r.Memory)
	case host.Usage:
		if r.Report != nil {
			renderReport(w, *r.Report)
			return
		}
		if len(r.Usage) == 0 {
			fmt.Fprintln(w, "使用量の記録はありません")
		}
		now := time.Now()
		for _, u := range r.Usage {
			renderUsageStyled(w, u, now, st)
		}
	case host.Stop:
		fmt.Fprintln(w, "停止を要求しました")
	case host.Rewind:
		fmt.Fprintln(w, "会話を巻き戻しました。/context で現在の履歴を確認できます")
	case host.Compact:
		fmt.Fprintf(w, "次回から、ここまでの %d ターンを短く引き継ぎます。全文は /history で確認できます\n", r.Compacted)
	case host.Clear:
		fmt.Fprintln(w, "次の送信から新しい会話を始めます。以前の履歴は保持します")
	default:
		fmt.Fprintln(w, "更新しました")
	}
}
