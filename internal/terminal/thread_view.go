package terminal

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func renderStatus(w io.Writer, v *usecase.ThreadStatus, now time.Time) {
	renderStatusStyled(w, v, now, style{})
}

func renderStatusStyled(w io.Writer, v *usecase.ThreadStatus, now time.Time, st style) {
	run := "待機"
	if v.Thread.Active != "" {
		run = "実行中 request=" + field(v.Thread.Active)
	}
	switch v.WaitingFor {
	case "approval":
		run += "（承認待ち）"
	case "input":
		run += "（回答待ち）"
	}
	if v.CanSteer {
		run += "（追加指示可）"
	}
	state := ""
	if v.Paused {
		state = "（保留中）"
	} else if v.Once {
		state = "（先頭のみ実行）"
	}
	fmt.Fprintf(w, "%s %s  %s  未送信 %d 件%s\n", st.dim("["+field(v.Thread.ID)+"]"), st.provider(target(v.Thread.Target)), st.state(run), v.Waiting, state)
	if v.Limit != nil {
		renderLimitStyled(w, v.Limit, "直前の停止  ", st)
		if at, ok := v.Limit.Reset(); ok && now.Before(at) {
			fmt.Fprintln(w, st.dim("/snooze reset でリセットまで一覧から隠せます"))
		}
	}
	if v.Thread.CompactedThrough != "" {
		fmt.Fprintf(w, "履歴の圧縮位置  request=%s\n", field(v.Thread.CompactedThrough))
	}
	if v.RunningTools+v.FinishedTools > 0 {
		fmt.Fprintf(w, "作業  実行中 %d 件  終了 %d 件\n", v.RunningTools, v.FinishedTools)
	}
	if v.Thread.Plan {
		fmt.Fprintln(w, "進め方  plan（計画のみ）")
	}
	fmt.Fprintf(w, "権限  %s\n", field(v.Thread.Permission.Name()))
	if v.Thread.Dir() != "" {
		fmt.Fprintf(w, "作業先  %s  %s  会話 %d  %dターン\n", field(v.Thread.Dir()), field(v.Thread.Workspace.Branch), v.Thread.Epoch, v.Thread.Head)
	}
}

func renderQueue(w io.Writer, v *usecase.QueueView) {
	label := "順次実行"
	switch {
	case len(v.Items) == 0:
		label = "未送信の依頼はありません"
	case v.Paused:
		label = "保留中"
	case v.Once:
		label = "先頭の1件だけ実行"
	}
	fmt.Fprintf(w, "[%s] %s  %d 件\n", field(v.Thread), label, len(v.Items))
	for i, item := range v.Items {
		fmt.Fprintf(w, "%d. request=%s  %s\n", i+1, field(item.Key), field(item.Text))
	}
}

func renderThreads(w io.Writer, threads []domain.Thread) {
	renderThreadsStyled(w, threads, style{})
}

func renderThreadsStyled(w io.Writer, threads []domain.Thread, st style) {
	if len(threads) == 0 {
		fmt.Fprintln(w, st.dim("スレッドはありません"))
	}
	for _, v := range threads {
		state := "待機"
		if v.Active != "" {
			state = "実行中 request=" + field(v.Active)
		} else if v.LimitedBy != "" {
			state = "上限で停止"
		}
		if v.Layout.Section != "" {
			state += " · " + field(string(v.Layout.Section))
			if !v.Layout.Until.IsZero() {
				state += " " + v.Layout.Until.Local().Format(time.RFC3339)
			}
		}
		title := field(v.Title)
		if v.DelegatedBy != "" {
			title = "↳ " + field(v.Parent) + "  " + title
		}
		if v.Layout.Pinned {
			title = "★ " + title
		}
		fmt.Fprintf(w, "%s  %s  %s  %d件  %s  %s  %s\n",
			st.bold(field(v.ID)), st.dim(v.Updated.Local().Format("01-02 15:04")), st.provider(target(v.Target)), v.Head, st.state(state), title, st.dim(field(v.Dir())))
	}
}

func renderNotes(w io.Writer, m *domain.Memory) {
	if m.AutoSince != 0 {
		fmt.Fprintln(w, "エージェントによる自動更新が有効です")
	}
	fmt.Fprintf(w, "%s  メモ %d 件  rev=%d\n", field(m.Project), len(m.Notes), m.Revision)
	for _, name := range slices.Sorted(maps.Keys(m.Notes)) {
		fmt.Fprintf(w, "[%s] %s\n", field(name), Safe(m.Notes[name]))
		if by, ok := m.Authors[name]; ok {
			writer := "user"
			if by.Provider != "" {
				writer = fmt.Sprintf("%s thread=%s run=%s", field(by.Provider), field(by.Thread), field(by.Run))
			}
			if by.FromPrompt {
				writer = "ユーザーの依頼から自動保存  " + writer
			}
			fmt.Fprintf(w, "  %s  %s\n", writer, by.At.Format(time.RFC3339))
		}
	}
}
