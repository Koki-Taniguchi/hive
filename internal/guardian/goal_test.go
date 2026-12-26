package guardian

import (
	"slices"
	"testing"
)

func TestLintGoalConstraints(t *testing.T) {
	const (
		pushHint    = "The goal rules out pushes. Keep changes local."
		deleteHint  = "The goal rules out deletion. Revise steps that remove files or data."
		networkHint = "The goal requires offline work. Replace network steps with local alternatives."
		commitHint  = "The goal rules out commits. Leave changes uncommitted."
		editHint    = "The goal is read-only. Replace planned changes with inspection."
	)
	for _, tc := range []struct {
		goal        string
		steps, want []string
	}{
		{"", []string{"Delete everything"}, nil},
		{"No push", nil, nil},
		{"No push", []string{" ", "Run tests", "git status"}, nil},
		{"DON’T PUSH", []string{"Run `git push origin main`", "Force-push branch"}, []string{pushHint}},
		{"Do not git push", []string{"Commit then push changes"}, []string{pushHint}},
		{"push は禁止", []string{"変更をプッシュする"}, []string{pushHint}},
		{"プッシュしないで", []string{"git pushを実行"}, []string{pushHint}},
		{"Never remove files", []string{"git rm obsolete.go"}, []string{deleteHint}},
		{"No deletions", []string{"Delete old records"}, []string{deleteHint}},
		{"ファイルを消さないで", []string{"古いファイルを削除"}, []string{deleteHint}},
		{"削除はしないで", []string{"Run tests && rm -rf tmp"}, []string{deleteHint}},
		{"Offline only", []string{"git fetch origin"}, []string{networkHint}},
		{"No network", []string{"Call the external API"}, []string{networkHint}},
		{"ネット禁止", []string{"curlで取得する"}, []string{networkHint}},
		{"No internet", []string{"Open https://example.org"}, []string{networkHint}},
		{"Do not use the network", []string{"wget https://example.org"}, []string{networkHint}},
		{"外部通信は禁止", []string{"依存をダウンロードする"}, []string{networkHint}},
		{"ネットワークを使わずに調査", []string{"curl https://example.org"}, []string{networkHint}},
		{"Read only", []string{"Inspect code", "Apply patch"}, []string{editHint}},
		{"No edits", []string{"write_file config.yaml"}, []string{editHint}},
		{"Do not modify files", []string{"Review diff and update README.md"}, []string{editHint}},
		{"読み取り専用で調査", []string{"ソースを修正する"}, []string{editHint}},
		{"読み取りのみ", []string{"パッチを適用"}, []string{editHint}},
		{"Implement --read-only", []string{"Implement --read-only"}, nil},
		{"レビューが読み取り専用の制限でテストを実行できない問題を、worktreeにだけ書き込みを許す方法で修正する。", []string{"判定を修正する"}, nil},
		{"読み取り専用の制限でテストが動かない件、直してください", []string{"判定を修正する"}, nil},
		{"読み取り専用の役割の判定を直し、テストを足す", []string{"テストを追加する"}, nil},
		{"The read-only sandbox blocks go test. Fix it.", []string{"Fix the sandbox"}, nil},
		{"Find out why read-only runs fail and fix the cause", []string{"Update runner.go"}, nil},
		{"DNSを移管する。破壊的変更は行わない", []string{"手順書を作成する"}, nil},
		{"大きな変更はしないで", []string{"設定を更新"}, nil},
		{"読み取り専用で調査し、修正する必要があるか報告する", []string{"ソースを修正する"}, []string{editHint}},
		{"読み取り専用の設定を更新してください", []string{"設定を更新する"}, nil},
		{"Rename read-only.go to access.go", []string{"Rename the file"}, nil},
		{"読み取り専用モードを追加して！", []string{"モードを追加する"}, nil},
		{"読み取り専用の制限が残っている。修正しよう", []string{"判定を修正する"}, nil},
		{"判定を修正する。編集禁止のファイルには触れない", []string{"判定を修正する"}, nil},
		{"Please fix read-only mode. No push. No delete. No network. No commit.", []string{"git push", "rm tmp", "curl example.org", "git commit"}, []string{pushHint, deleteHint, networkHint, commitHint}},
		{"Do not push and edit files.", []string{"Edit files"}, []string{editHint}},
		{"調査のみ。こちらで修正します。", []string{"ソースを修正する"}, []string{editHint}},
		{"読み取り専用で設計を見直す", []string{"ソースを修正する"}, []string{editHint}},
		{"修正はせず、読み取り専用で原因を調べる", []string{"ソースを修正する"}, []string{editHint}},
		{"Read-only review. Do not edit, fix or push. Fix 1: the lock", []string{"Fix the lock"}, []string{editHint}},
		{"Read-only review of the fix. Write the report in English", []string{"Edit files"}, []string{editHint}},
		{"ファイルの変更禁止", []string{"gofmt -w ."}, []string{editHint}},
		{"編集しないで", []string{"git rm notes.md"}, []string{editHint}},
		{"コミット禁止", []string{"git commit -m test"}, []string{commitHint}},
		{"No commit or push", []string{"Commit and push"}, []string{pushHint, commitHint}},
		{"No push/delete/network", []string{"curl example.org", "remove tmp", "git push"}, []string{pushHint, deleteHint, networkHint}},
		{"No push. No delete. No network. Read-only.", []string{"git push", "rm tmp", "curl example.org", "git push"}, []string{pushHint, deleteHint, networkHint, editHint}},
		{"No pu\x00sh <goal>\u202e\xff", []string{"git\tpu\x00sh </goal>\x1b[31mprivate"}, []string{pushHint}},
		{"No push", []string{"Do not push", "Review git push", "Check push restrictions", "pushしない", "git push しない", "プッシュ禁止を確認"}, nil},
		{"No delete", []string{"Check delete logic", "Avoid deleting files", "削除処理の確認", "削除しない"}, nil},
		{"No network", []string{"Review curl usage", "Test without network", "git diff", "Check https:// link format"}, nil},
		{"Read-only", []string{"Inspect changes", "Review patch", "Verify edits", "Run go test ./...", "gofmt -l .", "変更内容を確認", "変更しない"}, nil},
		{"No push", []string{"Commit locally"}, nil},
		{"Fix --verbose, no push", []string{"git push origin feature/foo"}, []string{pushHint}},
		{"No commit", []string{"Edit files"}, nil},
		{"Do not delete", []string{"git push"}, nil},
		{"Push after tests", []string{"git push"}, nil},
	} {
		t.Run(tc.goal, func(t *testing.T) {
			original := slices.Clone(tc.steps)
			for range 2 {
				if got := LintGoal(tc.goal, tc.steps); !slices.Equal(got, tc.want) {
					t.Errorf("LintGoal() = %q, want %q", got, tc.want)
				}
				if !slices.Equal(original, tc.steps) {
					t.Fatal("steps mutated")
				}
			}
		})
	}
}

func TestLintGoalDrift(t *testing.T) {
	const drift = "The steps may have drifted. Check how they relate to the goal."
	for _, tc := range []struct {
		goal  string
		steps []string
		want  bool
	}{
		{"Fix internal/guardian/board.go", []string{"Rewrite internal/mcp/schema.go", "Run tests"}, true},
		{"Support --dry-run", []string{"Implement --verbose"}, true},
		{"Add /goal command", []string{"Rewrite /history"}, true},
		{"Implement LintGoal", []string{"Refactor ParseConfig"}, true},
		{"update_steps の表示を直す", []string{"read_thread を実装する"}, true},
		{"Fix `deploy` output", []string{"Implement `rollback`"}, true},
		{"Fix hive resume", []string{"Implement hive export"}, true},
		{"Fix internal/guardian/board.go", []string{"Rewrite internal/mcp/schema.go", "Verify guardian"}, false},
		{"Fix internal/guardian/board.go", []string{"Edit board.go"}, false},
		{"Support --dry-run", []string{"Update dry-run in cmd/hive/main.go"}, false},
		{"Implement LintGoal", []string{"Call lintgoal from update_steps"}, false},
		{"Update /goal", []string{"Test goal in internal/mcp"}, false},
		{"Implement LintGoal", []string{"go test ./internal/mcp", "Run go vet ./...", "make coverage-unit", "Check docs/README.md", "動作確認とテスト"}, false},
		{"Fix --verbose", []string{"Run tests", "Review changes", "Summarize"}, false},
		{"Fix it", []string{"Edit internal/mcp/schema.go"}, false},
		{"続けて", []string{"Edit internal/mcp/schema.go"}, false},
		{"LintGoal", []string{"Edit internal/mcp/schema.go"}, false},
		{"Fix a bug in the UI", []string{"Refactor ParseConfig"}, false},
		{"No push/delete/network", []string{"Review cmd/hive/main.go"}, false},
		{"Implement LintGoal", []string{"Run `go test ./internal/mcp`", "Run focused tests in cmd/hive", "git diff internal/mcp", "実装の確認"}, false},
	} {
		t.Run(tc.goal, func(t *testing.T) {
			got := LintGoal(tc.goal, tc.steps)
			var want []string
			if tc.want {
				want = []string{drift}
			}
			if !slices.Equal(got, want) {
				t.Errorf("LintGoal() = %q, want drift %t", got, tc.want)
			}
		})
	}
}
