package terminal

import (
	"fmt"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func (c Client) renderTurn(result *usecase.Outcome, streamed string) {
	w, t := c.Out, result.Turn
	text := t.Reply.Text
	if c.activityMode() == "final" && t.Status == domain.Completed {
		text = t.Reply.FinalText()
	}
	if text != "" && text != streamed {
		if streamed != "" {
			fmt.Fprintln(w, "[確定した応答]")
		}
		fmt.Fprintln(w, Safe(text))
	}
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
	fmt.Fprintf(c.Err, "[%s] %s  %s  %s  request=%s\n", field(t.At.Thread), field(label), target(t.At.Target), field(string(t.Route)), field(t.Key))
	if t.Excerpt {
		fmt.Fprintf(c.Err, "引き継ぎに直前のやりとりの抜粋を使用しました（全文を省いたターン %d 件）\n", t.Omitted)
	} else if t.Omitted != 0 {
		fmt.Fprintf(c.Err, "引き継ぎで省略したターン %d 件\n", t.Omitted)
	}
	if t.SettingsWarning {
		fmt.Fprintln(c.Err, "userdata/settings.json を読み込めず、既定値で実行しました。設定と権限を確認してください。")
	}
	if t.ToolWarning != "" {
		fmt.Fprintln(c.Err, "MCP", Safe(t.ToolWarning))
	}
	if t.MemoryNote != "" {
		fmt.Fprintf(c.Err, "メモを保存  %s  /memory で確認できます\n", field(t.MemoryNote))
	}
	if t.MemorySkipped {
		fmt.Fprintln(c.Err, "メモの上限に達したため自動保存を見送りました")
	}
	if t.CaptureError != "" {
		fmt.Fprintln(c.Err, "チェックポイント取得失敗", Safe(t.CaptureError))
	}
	renderFailure(c.Err, t)
}

func (c Client) renderTimeline(op host.Op, v *usecase.Timeline, pending *domain.Turn) {
	w := c.Out
	fmt.Fprintf(w, "[%s] %s  %s  %s\n", field(v.Thread.ID), field(v.Thread.Title), target(v.Thread.Target), field(v.Thread.Dir()))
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
			fmt.Fprintf(w, "--- 会話 %d ---\n", epoch)
		}
		if turn.Route == policy.Imported {
			fmt.Fprintf(w, "[取り込み %s / %s]\n", target(turn.At.Target), field(turn.Key))
			if turn.Prompt != "" {
				fmt.Fprintf(w, "› %s\n", Safe(turn.Prompt))
			}
		} else {
			mode := ""
			if turn.Plan {
				mode = " plan"
			}
			fmt.Fprintf(w, "› %s\n[%s%s / %s / %s]\n", Safe(turn.Prompt), target(turn.At.Target), mode, field(string(turn.Status)), field(turn.Key))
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
			fmt.Fprintln(w, Safe(text))
		}
		if turn.CaptureError != "" {
			fmt.Fprintln(w, "チェックポイント取得失敗", Safe(turn.CaptureError))
		}
		renderFailure(w, turn)
	}
	if v.Thread.Active != "" && pending == nil && op == host.Context {
		fmt.Fprintf(w, "実行中 request=%s  実行元の端末で進捗を確認してください\n", field(v.Thread.Active))
	} else if (v.Thread.Active == "" || op == host.Show) && (epoch != v.Thread.Epoch || source != v.Thread.ID) {
		fmt.Fprintf(w, "--- 会話 %d（未送信）---\n", v.Thread.Epoch)
	}
}
