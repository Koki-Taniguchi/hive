package terminal

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"hive/internal/domain"
	"hive/internal/host"
	"hive/internal/policy"
	"hive/internal/usecase"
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
	if !machine {
		if interactive != nil {
			h.Confirm = interactive.Confirm
		}
		h.Started = func(thread, key string) {
			fmt.Fprintf(c.Err, "[%s] 開始  request=%s\n", field(thread), field(key))
		}
		h.Text = func(text string) {
			streamed.WriteString(text)
			fmt.Fprint(c.Out, Safe(text))
		}
	}
	r, err := c.API.Call(ctx, q, h)
	if streamed.Len() != 0 && !strings.HasSuffix(streamed.String(), "\n") {
		fmt.Fprintln(c.Out)
	}
	if err != nil {
		return r, err
	}
	if machine {
		return r, json.NewEncoder(c.Out).Encode(payload(q.Op, r))
	}
	c.render(q.Op, r, streamed.String())
	return r, nil
}

func payload(op host.Op, r host.Response) any {
	switch op {
	case host.Send:
		if r.Accepted != nil {
			return r
		}
		return r.Outcome
	case host.List:
		if r.Threads == nil {
			return []domain.Thread{}
		}
		return r.Threads
	case host.Show:
		return r.Timeline
	case host.Notes:
		return r.Memory
	case host.Usage:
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
	switch op {
	case host.List:
		if len(r.Threads) == 0 {
			fmt.Fprintln(w, "スレッドはありません")
		}
		for _, v := range r.Threads {
			state := "待機"
			if v.Active != "" {
				state = "実行中 request=" + field(v.Active)
			}
			fmt.Fprintf(w, "%s  %s  %s  %d件  %s  %s\n", field(v.ID), v.Updated.Local().Format("01-02 15:04"), target(v.Target), v.Head, state, field(v.Project))
		}
	case host.Send:
		if r.Accepted != nil {
			fmt.Fprintf(w, "[%s] 受理  request=%s\n", field(r.Accepted.Thread), field(r.Accepted.Key))
			return
		}
		t := r.Outcome.Turn
		if t.Reply.Text != "" && t.Reply.Text != streamed {
			if streamed != "" {
				fmt.Fprintln(w, "[確定した応答]")
			}
			fmt.Fprintln(w, Safe(t.Reply.Text))
		}
		label := string(t.Status)
		if r.Outcome.Replayed {
			label += " (再送)"
		}
		fmt.Fprintf(c.Err, "[%s] %s  %s  %s  request=%s\n", field(t.At.Thread), field(label), target(t.At.Target), field(string(t.Route)), field(t.Key))
		if t.Omitted != 0 {
			fmt.Fprintf(c.Err, "引き継ぎで省略したターン %d 件\n", t.Omitted)
		}
		if t.Failure != "" {
			fmt.Fprintln(c.Err, Safe(t.Failure))
		}
	case host.Show:
		v := r.Timeline
		fmt.Fprintf(w, "[%s] %s  %s\n", field(v.Thread.ID), target(v.Thread.Target), field(v.Thread.Project))
		var epoch uint64
		for _, turn := range v.Turns {
			if epoch != turn.At.Epoch {
				epoch = turn.At.Epoch
				fmt.Fprintf(w, "--- 会話 %d ---\n", epoch)
			}
			fmt.Fprintf(w, "› %s\n[%s / %s / %s]\n", Safe(turn.Prompt), target(turn.At.Target), field(string(turn.Status)), field(turn.Key))
			if turn.Reply.Text != "" {
				fmt.Fprintln(w, Safe(turn.Reply.Text))
			}
			if turn.Failure != "" {
				fmt.Fprintln(w, Safe(turn.Failure))
			}
		}
		if epoch != v.Thread.Epoch {
			fmt.Fprintf(w, "--- 会話 %d（未送信）---\n", v.Thread.Epoch)
		}
	case host.Notes:
		m := r.Memory
		fmt.Fprintf(w, "%s  メモ %d 件  rev=%d\n", field(m.Project), len(m.Notes), m.Revision)
		for _, name := range slices.Sorted(maps.Keys(m.Notes)) {
			fmt.Fprintf(w, "[%s] %s\n", field(name), Safe(m.Notes[name]))
		}
	case host.Usage:
		if len(r.Usage) == 0 {
			fmt.Fprintln(w, "使用量の記録はありません")
		}
		for _, u := range r.Usage {
			renderUsage(w, u)
		}
	case host.Stop:
		fmt.Fprintln(w, "停止を要求しました")
	case host.Clear:
		fmt.Fprintln(w, "次の送信から新しい会話を始めます。以前の履歴は保持します")
	default:
		fmt.Fprintln(w, "更新しました")
	}
}

func number(n *int64) string {
	if n == nil {
		return "?"
	}
	return strconv.FormatInt(*n, 10)
}
func renderUsage(w io.Writer, v usecase.Observation) {
	u := v.Usage
	fmt.Fprintf(w, "%s  [%s]  %s\n", target(v.Target), field(v.Thread), v.Ended.Local().Format(time.RFC3339))
	fmt.Fprintf(w, "  ターン %s  セッション累計 %s  文脈 %s/%s tokens\n", number(u.Tokens), number(u.SessionTokens), number(u.Context), number(u.Capacity))
	if len(u.Limits) == 0 {
		fmt.Fprintln(w, "  利用枠は未取得")
	} else if !v.LimitsAt.Equal(v.Ended) {
		fmt.Fprintf(w, "  利用枠の最終取得 %s\n", v.LimitsAt.Local().Format(time.RFC3339))
	}
	for _, q := range u.Limits {
		when := "不明"
		if q.ResetsAt != nil {
			when = q.ResetsAt.Local().Format(time.RFC3339)
		}
		fmt.Fprintf(w, "  %s  使用 %.1f%%  残り %.1f%%  リセット %s\n", field(q.Name), q.UsedPercent, max(0, 100-q.UsedPercent), when)
	}
}
