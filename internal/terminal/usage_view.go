package terminal

import (
	"fmt"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
	"io"
	"strconv"
	"time"
)

func number(n *int64) string {
	if n == nil {
		return "?"
	}
	return strconv.FormatInt(*n, 10)
}
func renderFailure(w io.Writer, t domain.Turn) {
	renderFailureStyled(w, t, style{})
}

func renderFailureStyled(w io.Writer, t domain.Turn, st style) {
	if l := t.Reply.Usage.Limit; l != nil {
		renderLimitStyled(w, l, "", st)
	} else if t.Failure != "" {
		fmt.Fprintln(w, st.red(Safe(t.Failure)))
	}
}

func renderLimit(w io.Writer, l *agent.StopLimit, prefix string) {
	renderLimitStyled(w, l, prefix, style{})
}

func renderLimitStyled(w io.Writer, l *agent.StopLimit, prefix string, st style) {
	fmt.Fprintln(w, st.red(prefix+l.Error()))
	if len(l.Windows) == 0 {
		fmt.Fprintln(w, "  リセット時刻は不明です")
	}
	for _, win := range l.Windows {
		when := "不明"
		if win.ResetsAt != nil {
			when = win.ResetsAt.Local().Format(time.RFC3339)
		}
		fmt.Fprintf(w, "  停止時の枠  %s  リセット %s\n", field(win.Name), when)
	}
}

func renderUsage(w io.Writer, v usecase.Observation, now time.Time) {
	renderUsageStyled(w, v, now, style{})
}

func renderUsageStyled(w io.Writer, v usecase.Observation, now time.Time, st style) {
	u := v.Usage
	if u.Model != "" {
		v.Target.Model = u.Model
	}
	if v.Ended.IsZero() {
		fmt.Fprintf(w, "%s  %s\n", st.provider(target(v.Target)), st.dim("["+field(v.Target.Profile[:min(len(v.Target.Profile), 8)])+"]"))
	} else {
		fmt.Fprintf(w, "%s  %s  %s\n", st.provider(target(v.Target)), st.dim("["+field(v.Thread)+"]"), st.dim(v.Ended.Local().Format(time.RFC3339)))
		fmt.Fprintf(w, "  ターン %s  CLI累計 %s  文脈 %s/%s tokens\n", number(u.Tokens), number(u.SessionTokens), number(u.Context), number(u.Capacity))
	}
	if u.Limit != nil {
		renderLimitStyled(w, u.Limit, "  前回の実行  ", st)
	}
	if v.Check != "" {
		msg := refreshMessage(v.Check)
		fmt.Fprintln(w, "  "+msg)
	}
	if len(u.Limits) == 0 {
		if v.Check == "" {
			fmt.Fprintln(w, "  利用枠は未取得")
		}
	} else if !v.LimitsAt.Equal(v.Ended) || v.Check != "" {
		fmt.Fprintf(w, "  利用枠の最終取得 %s\n", v.LimitsAt.Local().Format(time.RFC3339))
	}
	if !v.AccountAt.IsZero() {
		fmt.Fprintf(w, "  契約枠の情報 %s", v.AccountAt.Local().Format(time.RFC3339))
		if v.Allowed != nil {
			if *v.Allowed {
				fmt.Fprint(w, "  通常利用可")
			} else {
				fmt.Fprint(w, "  通常利用不可")
			}
		}
		if v.Resets != nil {
			fmt.Fprintf(w, "  リセットクレジット %d", *v.Resets)
		}
		fmt.Fprintln(w)
	}
	for _, q := range u.Limits {
		when := "不明"
		if q.ResetsAt != nil {
			when = q.ResetsAt.Local().Format(time.RFC3339)
		}
		state := ""
		if q.ResetsAt != nil && !q.ResetsAt.After(now) {
			state = "（リセット予定時刻を経過。再取得してください）"
		} else if q.UsedPercent >= 100 {
			state = "（上限到達）"
		}
		fmt.Fprintf(w, "  %s  %s使用 %.1f%%  残り %.1f%%  リセット %s%s\n", field(q.Name), st.usageBar(q.UsedPercent), q.UsedPercent, max(0, 100-q.UsedPercent), when, st.yellow(state))
	}
}

func refreshMessage(state string) string {
	switch state {
	case "updated":
		return "利用枠を取得しました"
	case "unavailable":
		return "取得失敗。ログイン状態や接続を確認してください"
	case "no_data":
		return "今回の応答に利用枠の値はありません"
	case "unsupported":
		return "この CLI は利用枠の取得に未対応です"
	case "busy":
		return "CLI の更新中です"
	case "not_installed":
		return "CLI が見つかりません"
	default:
		return "利用枠の取得状況は不明です"
	}
}
