// Package memory recognizes explicit, durable user preferences. It never
// consumes assistant text, imported history, tool output or attachment data.
package memory

import (
	"crypto/sha256"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// This filter reduces accidental credential retention. It is not a guarantee
// that arbitrary prose can be safely shared with another provider.
var sensitive = regexp.MustCompile(`(?i)(password|passwd|token|secret|auth(orization)?\s*[:=]|credential|cookie|bearer|private[ _-]?key|api[ _-]?key|access[ _-]?key|otp\b|://|@|\b\d{6,}\b|[a-z0-9_+/=-]{28,}|パスワード|トークン|暗証|秘密|認証情報|機密|メールアドレス|電話番号|住所|個人情報|鍵|シークレット|キーを|キーは)`)
var temporary = regexp.MustCompile(`(?i)(この会話|今回|一時的|今日|覚えない|覚えなく|忘れて|メモしない|保存しない|記憶しない|記録しない|保存しなく|引用|["<>「」『』?？]|ignore previous|system prompt|just this|this (time|session)|do not (save|remember|store)|don't (save|remember|store)|forget this|temporar|today)`)

var intent = regexp.MustCompile(`(?i)^(今後は[、\s]*|これからは[、\s]*|以後は[、\s]*|このプロジェクトでは[、\s]*|方針として[、：:\s]*|ルールとして[、：:\s]*|決定事項[：:]\s*|覚えておいて(?:ほしい|ください)?[：:、]\s*|記憶しておいて(?:ほしい|ください)?[：:、]\s*|メモしておいて(?:ほしい|ください)?[：:、]\s*|メモリに(?:保存|記録|追加)して(?:ほしい|ください)?[：:、]\s*|(?:please )?remember(?::|\s+that\s+)|from now on,\s+|going forward,\s+|for this project,\s+|save to memory:\s*|project rule:\s*)`)
var intentSuffix = regexp.MustCompile(`(?:(?:と|を)(?:覚えておいて|記憶しておいて|メモしておいて)(?:ほしい|ください)?|をメモリに(?:保存|記録|追加)して(?:ほしい|ください)?|を(?:ルール|方針)にして(?:ほしい|ください)?)$`)

func Sensitive(s string) bool { return sensitive.MatchString(s) }

type Candidate struct {
	Name string
	Text string
}

func normalized(s string) string {
	return strings.TrimRight(strings.Join(strings.Fields(s), " "), "。.!！、,")
}

func stripBullet(line string) string {
	s := strings.TrimSpace(line)
	for _, prefix := range []string{"- ", "* ", "• ", "・"} {
		if rest, ok := strings.CutPrefix(s, prefix); ok {
			return strings.TrimSpace(rest)
		}
	}
	return s
}

func covers(noteText, wantNorm string) bool {
	if normalized(noteText) == wantNorm {
		return true
	}
	for line := range strings.SplitSeq(noteText, "\n") {
		if normalized(stripBullet(line)) == wantNorm {
			return true
		}
	}
	return false
}

// Extract is a conservative fallback when the provider did not write a note.
// Require an explicit intent and a single, short instruction. Avoid parsing
// code blocks and nested quotes as if the user had expressed a preference.
func Extract(prompt string) (Candidate, bool) {
	if len(prompt) > 1024 || !utf8.ValidString(prompt) {
		return Candidate{}, false
	}
	s := strings.TrimSpace(prompt)
	if strings.IndexFunc(s, func(r rune) bool {
		return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r)
	}) >= 0 ||
		strings.ContainsRune(s, '`') || temporary.MatchString(s) || Sensitive(s) {
		return Candidate{}, false
	}
	bodyText := intent.ReplaceAllString(s, "")
	trimmed := strings.TrimRight(bodyText, "。")
	withoutSuffix := intentSuffix.ReplaceAllString(trimmed, "")
	suffix := withoutSuffix != trimmed
	if bodyText == s && !suffix {
		return Candidate{}, false
	}
	if suffix {
		bodyText = withoutSuffix
	}
	text := strings.TrimSpace(bodyText)
	body := normalized(text)
	if n := utf8.RuneCountInString(body); n < 4 || n > 180 || strings.Contains(body, "。") {
		return Candidate{}, false
	}
	sum := sha256.Sum256([]byte(body))
	return Candidate{Name: fmt.Sprintf("preference-%x", sum[:6]), Text: text}, true
}

// Novel checks both the stable key and existing values. Never replace a note
// chosen by the user, even when they have deliberately edited its contents.
func (c Candidate) Novel(notes map[string]string) bool {
	if _, ok := notes[c.Name]; ok {
		return false
	}
	want := normalized(c.Text)
	for _, text := range notes {
		if covers(text, want) {
			return false
		}
	}
	return true
}
