package terminal

import (
	"fmt"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func (c Client) renderTurn(result *usecase.Outcome, streamed string) {
	w, t, st := c.Out, result.Turn, c.style()
	text := t.Reply.Text
	if c.activityMode() == "final" && t.Status == domain.Completed {
		text = t.Reply.FinalText()
	}
	if text != "" && text != streamed {
		if streamed != "" {
			corrected := "[確定した応答]"
			if st.on {
				corrected = "── 確定した応答 ──"
			}
			fmt.Fprintln(w, st.dim(corrected))
		}
		fmt.Fprintln(w, c.renderMarkdown(text))
	}
	if st.on {
		c.turnSummary(t, result.Replayed)
	} else {
		label := string(t.Status)
		if t.Plan {
			label += " plan"
		}
		if t.At.Permission != "" {
			label += " " + t.At.Permission.Name()
		}
		if result.Replayed {
			label += " (再送)"
		}
		fmt.Fprintf(c.Err, "%s %s  %s  %s  %s\n",
			st.dim("["+field(t.At.Thread)+"]"), st.state(field(label)), st.provider(target(t.At.Target)), st.dim(field(string(t.Route))), st.dim("request="+field(t.Key)))
	}
	if t.Excerpt {
		fmt.Fprintln(c.Err, st.yellow(fmt.Sprintf("引き継ぎに直前のやりとりの抜粋を使用しました（全文を省いたターン %d 件）", t.Omitted)))
	} else if t.Omitted != 0 {
		fmt.Fprintln(c.Err, st.dim(fmt.Sprintf("引き継ぎで省略したターン %d 件", t.Omitted)))
	}
	if t.SettingsWarning {
		fmt.Fprintln(c.Err, st.yellow("userdata/settings.json を読み込めず、既定値で実行しました。設定と権限を確認してください。"))
	}
	if t.ToolWarning != "" {
		fmt.Fprintln(c.Err, st.yellow("MCP"), Safe(t.ToolWarning))
	}
	if t.MemoryNote != "" {
		fmt.Fprintf(c.Err, "%s  %s  %s\n", st.green("メモを保存"), field(t.MemoryNote), st.dim("/memory で確認できます"))
	}
	if t.MemorySkipped {
		fmt.Fprintln(c.Err, st.yellow("メモの上限に達したため自動保存を見送りました"))
	}
	if t.CaptureError != "" {
		fmt.Fprintln(c.Err, st.yellow("チェックポイント取得失敗"), Safe(t.CaptureError))
	}
	renderFailureStyled(c.Err, t, st)
}

// turnSummary closes a turn with one line: "● claude/opus · 12s · 705 tokens".
// Thread and request IDs stay available through /status and /context.
func (c Client) turnSummary(t domain.Turn, replayed bool) {
	st := c.style()
	var notes []string
	if t.Status != domain.Completed {
		notes = append(notes, st.state(field(string(t.Status))))
	}
	if t.Plan {
		notes = append(notes, "plan")
	}
	if p := t.At.Permission; p != "" && p != policy.Default {
		notes = append(notes, field(p.Name()))
	}
	if replayed {
		notes = append(notes, "再送")
	}
	if d := t.Ended.Sub(t.Started); !t.Started.IsZero() && d > 0 {
		notes = append(notes, turnElapsed(d))
	}
	if n := t.Reply.Usage.Tokens; n != nil {
		notes = append(notes, tokenCount(*n)+" tokens")
	}
	line := st.tone(string(t.Status))("●") + " " + st.provider(target(t.At.Target))
	for _, note := range notes {
		line += st.dim(" · ") + note
	}
	fmt.Fprintf(c.Err, "\n%s\n", line)
}

// turnElapsed reads like "8s", "2m05s" or "1h02m".
func turnElapsed(d time.Duration) string {
	s := int(d.Round(time.Second) / time.Second)
	switch {
	case s < 60:
		return fmt.Sprintf("%ds", s)
	case s < 3600:
		return fmt.Sprintf("%dm%02ds", s/60, s%60)
	default:
		return fmt.Sprintf("%dh%02dm", s/3600, s%3600/60)
	}
}

// tokenCount reads like "705", "12.3k" or "1.2M".
func tokenCount(n int64) string {
	switch {
	case n < 1000:
		return fmt.Sprint(n)
	case n < 999_950:
		return fmt.Sprintf("%.1fk", float64(n)/1000)
	default:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	}
}

func (c Client) renderTimeline(op host.Op, v *usecase.Timeline, pending *domain.Turn) {
	w, st := c.Out, c.style()
	fmt.Fprintf(w, "%s %s  %s  %s\n", st.dim("["+field(v.Thread.ID)+"]"), st.bold(field(v.Thread.Title)), st.provider(target(v.Thread.Target)), st.dim(field(v.Thread.Dir())))
	if origin := v.Thread.Import; origin.Provider != "" {
		fmt.Fprintf(w, "%s から %d 件取り込み（省略 %d 件）\n", field(origin.Provider), origin.Read-origin.Omitted, origin.Omitted)
	}
	if v.Thread.DelegatedBy != "" {
		fmt.Fprintf(w, "委任元 %s  実行ID %s\n", field(v.Thread.Parent), field(v.Thread.DelegatedBy))
	} else if v.Thread.Parent != "" || v.Thread.Prefix != "" {
		fmt.Fprintf(w, "parent=%s  prefix=%s\n", field(v.Thread.Parent), field(v.Thread.Prefix))
	}
	if v.Thread.Workspace.Branch != "" {
		fmt.Fprintf(w, "branch=%s  project=%s\n", field(v.Thread.Workspace.Branch), field(v.Thread.Project))
	}
	var epoch uint64
	var source string
	for _, turn := range v.Turns {
		if source != turn.At.Thread && turn.At.Thread != "" && turn.At.Thread != v.Thread.ID {
			fmt.Fprintf(w, "--- 引き継ぎ元 %s ---\n", field(turn.At.Thread))
		}
		if epoch != turn.At.Epoch || source != turn.At.Thread {
			source = turn.At.Thread
			epoch = turn.At.Epoch
			fmt.Fprintln(w, st.dim(fmt.Sprintf("--- 会話 %d ---", epoch)))
		}
		if turn.Route == policy.Imported {
			fmt.Fprintf(w, "%s\n", st.dim(fmt.Sprintf("[取り込み %s / %s]", target(turn.At.Target), field(turn.Key))))
			if turn.Prompt != "" {
				fmt.Fprintf(w, "%s %s\n", st.boldCyan("›"), Safe(turn.Prompt))
			}
		} else {
			mode := ""
			if turn.Plan {
				mode = " plan"
			}
			fmt.Fprintf(w, "%s %s\n[%s%s / %s / %s]\n", st.boldCyan("›"), Safe(turn.Prompt), st.provider(target(turn.At.Target)), mode, st.state(field(string(turn.Status))), st.dim(field(turn.Key)))
		}
		for _, ref := range turn.Files {
			fmt.Fprintf(w, "  ↳ 添付 %s\n", fileLabel(ref))
		}
		for _, extra := range turn.Steers {
			fmt.Fprintf(w, "  ↳ 追加指示 %s [%s] %s\n", field(extra.Key), field(string(extra.Delivery)), field(extra.Text))
		}
		c.pastActivity(w, turn.Reply.Activity, op == host.Show)
		if turn.Reply.Text != "" {
			text := turn.Reply.Text
			if c.activityMode() == "final" && turn.Status == domain.Completed && op != host.Show {
				text = turn.Reply.FinalText()
			}
			fmt.Fprintln(w, c.renderMarkdown(text))
		}
		if turn.CaptureError != "" {
			fmt.Fprintln(w, "チェックポイント取得失敗", Safe(turn.CaptureError))
		}
		renderFailureStyled(w, turn, st)
	}
	if v.Thread.Active != "" && pending == nil && op == host.Context {
		fmt.Fprintf(w, "実行中 request=%s  実行元の端末で進捗を確認してください\n", field(v.Thread.Active))
	} else if (v.Thread.Active == "" || op == host.Show) && (epoch != v.Thread.Epoch || source != v.Thread.ID) {
		fmt.Fprintf(w, "--- 会話 %d（未送信）---\n", v.Thread.Epoch)
	}
}
