package terminal

import (
	"path"
	"strings"
	"unicode"

	"github.com/Koki-Taniguchi/hive/internal/lineinput"
)

type commandDoc struct {
	name   string
	desc   string
	submit bool // immediately execute on Enter without needing arguments
}

var popupCommands = []commandDoc{
	{"/model", "CLI とモデルを選択", true},
	{"/effort", "推論 Effort (low/medium/high/xhigh/max) を選択", true},
	{"/orch", "ロール別自動ルーティング＆自律委任を切替", true},
	{"/team", "ロールごとのモデル・effort 編成を表示・変更", true},
	{"/resume", "会話を一覧から再開", true},
	{"/status", "実行状況・作業先・利用枠を表示", true},
	{"/usage", "トークン使用量と利用枠を確認", true},
	{"/diff", "作業先の差分を表示", true},
	{"/mention", "ファイルや行範囲を次の依頼に添付", false},
	{"/permissions", "権限モードを選択・変更", true},
	{"/auto", "Auto モード（自動審査）を有効化", true},
	{"/dangerous", "DANGEROUS モード（確認なし継続）を切替", true},
	{"/plan", "計画モードに切替 / 計画を依頼", false},
	{"/memory", "プロジェクトメモを表示・編集", true},
	{"/global-memory", "全体メモを表示・編集", true},
	{"/draft", "下書きと添付を退避・復元", true},
	{"/compact", "これまでの会話を短く引き継ぐ", true},
	{"/clear", "画面を消して新しい会話を開始", true},
	{"/new", "新しい会話を開始", true},
	{"/worktree", "専用ブランチ・worktree で開始", false},
	{"/scratch", "一時的な作業先で開始", true},
	{"/fork", "現在の会話から分岐", false},
	{"/rewind", "指定した実行IDまで巻き戻す", false},
	{"/history", "スレッドのすべての履歴を表示", true},
	{"/context", "現在の会話履歴を表示", true},
	{"/threads", "スレッド一覧を表示", true},
	{"/search", "会話と本文を検索", false},
	{"/git", "Git の状態を表示", true},
	{"/queue", "待機列を表示・編集", true},
	{"/steer", "実行中のターンに追加指示を送信", false},
	{"/busy", "実行中の通常入力の扱いを選択", false},
	{"/bg", "バックグラウンドで送信", false},
	{"/follow", "実行中の応答をライブ表示", true},
	{"/stop", "実行中の依頼を停止", true},
	{"/rename", "会話のタイトルを変更", false},
	{"/retitle", "最初の依頼からタイトルを再生成", true},
	{"/pin", "一覧の先頭に固定", true},
	{"/unpin", "固定を解除", true},
	{"/settle", "済んだ会話として整理", true},
	{"/snooze", "指定期間またはリセットまで隠す", false},
	{"/archive", "一覧と検索から外す", true},
	{"/restore", "整理・スヌーズ・アーカイブから戻す", true},
	{"/undo-state", "直前の状態変更を5秒以内に取消", true},
	{"/help", "操作一覧を表示", true},
	{"/exit", "hive を終了", true},
}

type mentionDoc struct {
	name string
	desc string
}

var popupDelegates = []mentionDoc{
	{"@codex", "Codex に委任"},
	{"@claude", "Claude Code に委任"},
	{"@agy", "Antigravity に委任"},
	{"@pi", "Pi に委任"},
	{"@opus", "Claude Opus に委任"},
	{"@sonnet", "Claude Sonnet に委任"},
	{"@haiku", "Claude Haiku に委任"},
}

func (c Client) popup(d dialogue, prefix string, cachedFiles func(dir string) []string) lineinput.Popup {
	if prefix == "" || strings.Contains(prefix, "\n") {
		return lineinput.Popup{}
	}
	// 1. Slash command popup when typing "/..." at start of input.
	if strings.HasPrefix(prefix, "/") && !strings.ContainsAny(prefix, " \t") {
		q := strings.ToLower(prefix)
		var items []lineinput.PopupItem
		for _, cmd := range popupCommands {
			if cmd.name == "/plan" && !c.supportsPlan(d.provider) {
				continue
			}
			if strings.HasPrefix(cmd.name, q) {
				ins := cmd.name
				if !cmd.submit {
					ins += " "
				}
				items = append(items, lineinput.PopupItem{
					Label:       cmd.name,
					Description: cmd.desc,
					Insert:      ins,
					Submit:      cmd.submit,
				})
			}
		}
		if len(items) == 0 {
			for _, cmd := range popupCommands {
				if cmd.name == "/plan" && !c.supportsPlan(d.provider) {
					continue
				}
				if strings.Contains(cmd.name, q[1:]) {
					ins := cmd.name
					if !cmd.submit {
						ins += " "
					}
					items = append(items, lineinput.PopupItem{
						Label:       cmd.name,
						Description: cmd.desc,
						Insert:      ins,
						Submit:      cmd.submit,
					})
				}
			}
		}
		if len(items) == 1 && items[0].Label == q {
			return lineinput.Popup{}
		}
		return lineinput.Popup{Title: "コマンド", Start: 0, Items: items}
	}

	// 2. /mention file fuzzy search popup.
	if rest, ok := strings.CutPrefix(prefix, "/mention "); ok && !strings.HasPrefix(strings.TrimLeft(rest, " \t"), "--") {
		trimmed := strings.TrimLeft(rest, " \t")
		if !strings.ContainsAny(trimmed, " \t#") {
			files := cachedFiles(d.dir)
			matched := filterWorkspaceFiles(files, trimmed, 16)
			start := len([]rune(prefix)) - len([]rune(trimmed))
			items := make([]lineinput.PopupItem, len(matched))
			for i, p := range matched {
				items[i] = lineinput.PopupItem{
					Label:       p,
					Description: path.Dir(p),
					Insert:      p,
					Submit:      true,
				}
			}
			return lineinput.Popup{Title: "ファイル添付 (/mention)", Start: start, Items: items}
		}
	}

	// 3. @ delegation / workspace file mention popup at current word.
	runes := []rune(prefix)
	wordStart := len(runes)
	for wordStart > 0 && !unicode.IsSpace(runes[wordStart-1]) {
		wordStart--
	}
	word := string(runes[wordStart:])
	if query, ok := strings.CutPrefix(word, "@"); ok {
		q := strings.ToLower(query)
		var items []lineinput.PopupItem
		for _, del := range popupDelegates {
			if q == "" || strings.Contains(strings.ToLower(del.name), q) {
				items = append(items, lineinput.PopupItem{
					Label:       del.name,
					Description: del.desc,
					Insert:      del.name + " ",
				})
			}
		}
		if files := cachedFiles(d.dir); len(files) > 0 {
			for _, p := range filterWorkspaceFiles(files, query, 12) {
				items = append(items, lineinput.PopupItem{
					Label:       "@" + p,
					Description: "ファイル参照",
					Insert:      p + " ",
				})
			}
		}
		return lineinput.Popup{Title: "@ 委任 / ファイル参照", Start: wordStart, Items: items}
	}
	return lineinput.Popup{}
}

func filterWorkspaceFiles(paths []string, query string, limit int) []string {
	tokens := strings.Fields(strings.ToLower(query))
	var exact, rest []string
	for _, p := range paths {
		lower := strings.ToLower(p)
		ok := true
		for _, tok := range tokens {
			if !strings.Contains(lower, tok) {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		base := strings.ToLower(path.Base(p))
		if len(tokens) > 0 && strings.HasPrefix(base, tokens[0]) {
			exact = append(exact, p)
		} else {
			rest = append(rest, p)
		}
	}
	out := append(exact, rest...)
	if limit > 0 && len(out) > limit {
		return out[:limit]
	}
	return out
}
