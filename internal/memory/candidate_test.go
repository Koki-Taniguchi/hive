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
