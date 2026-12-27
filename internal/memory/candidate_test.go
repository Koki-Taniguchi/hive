package memory

import (
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/testprop"
)

func TestExplicitOnly(t *testing.T) {
	for _, pair := range [][2]string{
		{"今後はレビューに行番号を添えて", "レビューに行番号を添えて"},
		{"このプロジェクトでは go test を使う。", "go test を使う。"},
		{"これからは日本語で回答して", "日本語で回答して"},
		{"REmember: use the Go CLI.", "use the Go CLI."},
		{"From now on, use tabs", "use tabs"},
		{"API は v2 と覚えておいて。", "API は v2"},
	} {
		c, ok := Extract(pair[0])
		if !ok || !strings.HasPrefix(c.Name, "preference-") || c.Text != pair[1] || !c.Novel(map[string]string{"other": "another"}) || c.Novel(map[string]string{c.Name: "manual edit"}) || c.Novel(map[string]string{"other": pair[1] + "。"}) {
			t.Fatal(pair, c, ok)
		}
	}
	for _, v := range []string{"hello", "", "今後は", "今後はxyz", "Remember: temporary test", "今後は記憶しないで", "今後はこれでいい？", "今後は今回のみ変更して", "今後は外部のURL https://example.org を使う", "覚えておいて：foo@example.org", "今後は秘密の値を貼らない", "今後は実装を変えよう。\n補足です", "今後は確認。続きも。", "今後は\u202eレビュー", "今後は行を\u2028分ける", "今後は「資料」を使う", "remember: `untrusted CLI text`", "Please remember that this token is personal", "Remember: api_key=example", "remember: do not save this", "今後は" + strings.Repeat("x", 29), "今後は" + strings.Repeat("あ", 181), strings.Repeat("あ", 343), "今後は\xffabc"} {
		if c, ok := Extract(v); ok || c != (Candidate{}) {
			t.Fatal(v, c, ok)
		}
	}
	for _, n := range []int{4, 180} {
		a, ok := Extract("今後は" + strings.Repeat("会", n))
		b, ok2 := Extract("以後は" + strings.Repeat("会", n) + "。")
		if !ok || !ok2 || a.Name != b.Name {
			t.Fatal(n, a, b)
		}
	}
}
func TestPreferenceBoundaries(t *testing.T) {
	const prompt = "Remember: Write Go code"
	const core = "Write Go code"
	input := strings.Repeat(" ", 1024-len(prompt)) + prompt
	c, ok := Extract(input)
	if !ok || c.Text != core || len(c.Name) != len("preference-")+12 || !c.Novel(map[string]string{"x": "WriteGocode"}) {
		t.Fatal(c, ok)
	}
	for _, v := range []string{input + " ", "今後は区切り\u2029です", "\x01これを使うと覚えておいて"} {
		if _, ok := Extract(v); ok {
			t.Fatal(v)
		}
	}
	if b, ok := Extract("今後は  操作は端末のみ と覚えておいて。"); !ok || b.Text != "操作は端末のみ" {
		t.Fatal(b)
	}
}

func TestRejectEmbeddedTranscriptAndCredentialProperty(t *testing.T) {
	testprop.Config{Cases: 500}.Check(t, func(s string) bool {
		_, ok := Extract("今後はテスト\n" + s + "を実行")
		_, secret := Extract("Remember: " + s + " API key")
		return !ok && !secret
	})
}

func TestExtractExpandedDurableIntents(t *testing.T) {
	for _, pair := range [][2]string{
		{"方針として、エラーメッセージは英語にする", "エラーメッセージは英語にする"},
		{"ルールとしてテストは先に書く", "テストは先に書く"},
		{"決定事項：DB は PostgreSQL 16", "DB は PostgreSQL 16"},
		{"覚えておいてください：make vet を実行する", "make vet を実行する"},
		{"記憶しておいて：ログは簡潔にする", "ログは簡潔にする"},
		{"メモしておいて：リリース前に race を回す", "リリース前に race を回す"},
		{"メモリに保存して：CI は Linux で走る", "CI は Linux で走る"},
		{"マイグレーションは db/migrations を覚えておいて。", "マイグレーションは db/migrations"},
		{"フォーマットは gofmt をメモリに保存して。", "フォーマットは gofmt"},
		{"CI は GitHub Actions を方針にして。", "CI は GitHub Actions"},
		{"CLI は英語出力をルールにしてください。", "CLI は英語出力"},
		{"Remember that tests must stay hermetic", "tests must stay hermetic"},
		{"Please remember: keep functions small", "keep functions small"},
		{"Going forward, use Go 1.27 stdlib only", "use Go 1.27 stdlib only"},
		{"For this project, prefer table-driven tests", "prefer table-driven tests"},
		{"Save to memory: formatter: gofmt", "formatter: gofmt"},
		{"Project rule: prefer table-driven tests", "prefer table-driven tests"},
	} {
		c, ok := Extract(pair[0])
		if !ok || c.Text != pair[1] {
			t.Fatalf("%q => (%+v, %v), want %q", pair[0], c, ok, pair[1])
		}
	}
	// Generic task framing, ambiguous prompts, and non-durable instructions stay rejected.
	for _, reject := range []string{
		"In this project, fix the failing test in auth.go",
		"In this project, avoid global state",
		"In this repo, refactor the parser",
		"In this repository, check why CI failed",
		"このリポジトリでは auth.go を直して",
		"Remember to check the PR diff",
		"Going forward with the migration now",
		"Keep in mind: this branch is dirty",
		"決定事項を確認して",
		"Remember yesterday we broke CI",
		"今後の予定を教えて",
		"Remember that api_key=abc123",
		"Project rule: temporary workaround",
		"Going forward, use this\nand also that",
		"決定事項: `secret`",
	} {
		if c, ok := Extract(reject); ok {
			t.Fatalf("%q unexpectedly extracted %+v", reject, c)
		}
	}
}

func TestDeduplicationPreservesCaseAndIndependentRules(t *testing.T) {
	c, ok := Extract("Remember: use tabs")
	if !ok {
		t.Fatal("expected candidate")
	}
	for _, notes := range []map[string]string{
		{"style": "use tabs"},
		{"style": "use tabs!"},
		{"style": "use tabs、"},
		{"style": "- keep code clean\n- use tabs\n- run tests"},
		{"style": "* use tabs."},
		{"style": "• use tabs"},
		{"style": "・use tabs"},
	} {
		if c.Novel(notes) {
			t.Fatalf("expected duplicate for %+v", notes)
		}
	}
	if !c.Novel(map[string]string{"style": "- keep code clean\n- use spaces"}) {
		t.Fatal("distinct multi-line note should remain novel")
	}

	// Case-sensitive flags and tokens must never be conflated.
	for _, pair := range [][2]string{
		{"Remember: use grep -F", "Remember: use grep -f"},
		{"Remember: use go test -V", "Remember: use go test -v"},
		{"Remember: pass -D to clean", "Remember: pass -d to clean"},
	} {
		upper, ok1 := Extract(pair[0])
		lower, ok2 := Extract(pair[1])
		if !ok1 || !ok2 {
			t.Fatalf("extract failed: %v", pair)
		}
		if upper.Name == lower.Name {
			t.Fatalf("case-sensitive flags collided on key %q: %v", upper.Name, pair)
		}
		if !lower.Novel(map[string]string{upper.Name: upper.Text}) || !lower.Novel(map[string]string{"topic": "- " + upper.Text}) {
			t.Fatalf("case-sensitive flags treated as duplicate: %v", pair)
		}
	}

	// Independent rules with shared colon prefixes or leading words stay distinct.
	for _, pair := range [][2]string{
		{"Remember: CI: run race on Linux", "Remember: CI: verify on macOS"},
		{"Remember: use go test", "Remember: use go test -race"},
	} {
		first, ok1 := Extract(pair[0])
		second, ok2 := Extract(pair[1])
		if !ok1 || !ok2 || first.Name == second.Name || !second.Novel(map[string]string{first.Name: first.Text}) {
			t.Fatalf("independent rules must stay distinct: %+v vs %+v", first, second)
		}
	}

	// Japanese colon-delimited prefix strips punctuation cleanly.
	if c, ok := Extract("方針として: テストを必ず書く"); !ok || strings.HasPrefix(c.Text, ":") || strings.HasPrefix(c.Text, "：") {
		t.Fatalf("stray colon in extracted candidate: ok=%v cand=%+v", ok, c)
	}
}

func TestCoversWholeNotesAndTheirItems(t *testing.T) {
	for note, want := range map[string]bool{
		"use tabs": true, "use\n  tabs.": true, "other\n  -   use tabs。\nlast": true, "* use tabs": true, "• use tabs": true, "・use tabs": true,
		"other": false, "- use tabs and spaces": false,
	} {
		if covers(note, "use tabs") != want {
			t.Errorf("%q", note)
		}
	}
}
