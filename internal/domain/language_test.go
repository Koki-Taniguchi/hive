package domain

import "testing"

func TestLanguageCatalogAndLookup(t *testing.T) {
	list := Languages()
	if len(list) == 0 {
		t.Fatal("empty language list")
	}
	list[0].Code = "mutated"
	if got := Languages(); got[0].Code == "mutated" {
		t.Fatal("Languages returned backing slice")
	}
	for _, tc := range []struct {
		code      string
		wantCode  string
		wantName  string
		wantOK    bool
		checkable bool
	}{
		{"ja", "ja", "Japanese", true, true},
		{"JA", "ja", "Japanese", true, true},
		{"en", "en", "English", true, true},
		{"zh", "zh", "Simplified Chinese", true, true},
		{"ko", "ko", "Korean", true, true},
		{"es", "es", "Spanish", true, false},
		{"fr", "fr", "French", true, false},
		{"de", "de", "German", true, false},
		{"pt", "pt", "Portuguese", true, false},
		{"none", "", "", false, false},
		{"", "", "", false, false},
		{"xx", "", "", false, false},
	} {
		got, ok := LanguageByCode(tc.code)
		if ok != tc.wantOK || got.Code != tc.wantCode || got.Name != tc.wantName || got.CheckableScript() != tc.checkable {
			t.Fatalf("LanguageByCode(%q) = (%+v, %v)", tc.code, got, ok)
		}
	}
}

func TestLanguageWrote(t *testing.T) {
	mustLang := func(code string) Language {
		t.Helper()
		l, ok := LanguageByCode(code)
		if !ok {
			t.Fatalf("missing %s", code)
		}
		return l
	}
	ja := mustLang("ja")
	en := mustLang("en")
	zh := mustLang("zh")
	ko := mustLang("ko")
	es := mustLang("es")

	for _, tc := range []struct {
		name string
		lang Language
		text string
		want bool
	}{
		{"symbols only ja", ja, "123 + 456 = 579 !!!", true},
		{"symbols only es", es, "--- 42 ---", true},
		{"japanese plain", ja, "設定ファイルを確認して更新します。", true},
		{"japanese with many identifiers", ja, "internal/domain/settings.go の Preferences.Language と Settings.Validate を更新し、`go test ./internal/domain` と saveLanguage を確認します。", true},
		{"japanese with katakana prolonged mark and iteration mark", ja, "コードレビューを色々と確認する。", true},
		{"japanese with backticked non-ascii", ja, "`設定` を確認する。", true},
		{"japanese with unmatched backtick", ja, "`設定ファイルを確認する。", true},
		{"english rejected by ja", ja, "Checking internal/domain/settings.go to update Preferences.Language.", false},
		{"english quoting short japanese rejected by ja", ja, "The user wrote こんにちは in internal/domain/language.go, so check the parser carefully.", false},
		{"bare path rejected by ja", ja, "internal/domain/settings.go", false},
		{"bare backtick identifier rejected by ja", ja, "`saveLanguage`", false},
		{"chinese rejected by ja", ja, "检查设置文件并更新配置。", false},
		{"chinese accepted by zh", zh, "检查 internal/domain/settings.go 中的 Preferences.Language 配置。", true},
		{"chinese with iteration mark", zh, "处处检查配置。", true},
		{"chinese with 々", zh, "人々检查配置。", true},
		{"japanese rejected by zh", zh, "設定ファイルを確認して更新します。", false},
		{"katakana prolonged mark rejected by zh", zh, "コード設定確認", false},
		{"korean with identifiers", ko, "internal/domain/settings.go의 Preferences.Language를 확인합니다.", true},
		{"japanese rejected by ko", ko, "設定ファイルを確認します。", false},
		{"english accepted by en", en, "Check internal/domain/settings.go for Preferences.Language and well-known flags.", true},
		{"japanese with long paths rejected by en", en, "internal/domain/settings.go の Preferences.Language と saveLanguage を確認します。", false},
		{"japanese with iteration mark rejected by en", en, "色々確認する", false},
		{"spanish cannot be proven by script", es, "Revisando la configuración del proyecto.", false},
		{"english not skipped for spanish", es, "Checking the project configuration.", false},
		{"model version token in japanese", ja, "claude-haiku-5-5 で翻訳します。", true},

		// Ratio boundaries for each language
		{"ja single hiragana", ja, "あ", true},
		{"ja single katakana", ja, "ア", true},
		{"ja ratio at limit", ja, "あabc", true},
		{"ja ratio above limit", ja, "あabcd", false},
		{"en ratio at limit", en, "abcあ", true},
		{"en ratio below limit", en, "abあ", false},
		{"en equal native and other", en, "aあ", false},
		{"en accumulates latin across tokens", en, "aa bb あ", true},
		{"zh ratio at limit", zh, "漢abc", true},
		{"zh ratio above limit", zh, "漢abcd", false},
		{"zh rejects hiragana despite high han ratio", zh, "漢字漢字あ", false},
		{"zh rejects katakana despite high han ratio", zh, "漢字漢字ア", false},
		{"zh rejects prolonged mark despite high han ratio", zh, "漢字漢字ー", false},
		{"zh rejects prolonged mark with hiragana", zh, "漢字漢字ーあ", false},
		{"ko ratio at limit", ko, "한abc", true},
		{"ko ratio above limit", ko, "한abcd", false},
		{"ko rejects han only", ko, "漢字", false},
		{"ko rejects mostly kana", ko, "한ああああ", false},

		// Prolonged mark and iteration mark handling
		{"ja kanji with prolonged mark", ja, "漢ー", true},
		{"ja prolonged mark counts as native", ja, "ーab", true},
		{"en counts prolonged mark as other", en, "aaー", false},
		{"ja iteration mark counts as native", ja, "あ々aaaa", true},
		{"zh iteration mark counts as native", zh, "々ab", true},
		{"en counts iteration mark as other", en, "aa々", false},
		{"ko counts iteration mark as other", ko, "々", false},

		// Backtick and identifier scanning
		{"ja single-letter ident", ja, "a", false},
		{"ja single-letter backtick", ja, "`a`", false},
		{"ja digits-only backtick", ja, "`123`", true},
		{"ja closed ascii backtick", ja, "あ`abcd`", true},
		{"ja two backticks within limit", ja, "あ`a``b`", true},
		{"ja plain text before backtick", ja, "abcd`x`あ", false},
		{"ja unclosed backtick is plain", ja, "あ`abcd", false},
		{"ja text between backtick pairs is plain", ja, "あ`a`abcd`", false},
		{"ja text after backtick still scanned", ja, "`a`あ", true},
		{"ja newline breaks backtick", ja, "あ`abcd\n`", false},
		{"ja non-ascii byte breaks backtick", ja, "あ`\x80abcd`", false},
		{"ja two code tokens within limit", ja, "あa_b c_d", true},
		{"ja code token does not bleed into next word", ja, "あa_b cdef", false},
		{"ja text after ident still scanned", ja, "aあ", true},
		{"en three code tokens meet ratio", en, "a_b c_d e_f あ", true},
		{"en two code tokens below ratio", en, "a_b c_d あ", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.lang.Wrote(tc.text); got != tc.want {
				t.Fatalf("%s.Wrote(%q) = %v, want %v", tc.lang.Code, tc.text, got, tc.want)
			}
		})
	}
}

func TestLanguageHelpers(t *testing.T) {
	for _, tc := range []struct {
		s    string
		want bool
	}{
		{"", true},
		{"abc", true},
		{"\x7f", true},
		{"\n", false},
		{"a\nb", false},
		{"\x80", false},
		{"あ", false},
	} {
		if got := isASCIIInline(tc.s); got != tc.want {
			t.Errorf("isASCIIInline(%q) = %v, want %v", tc.s, got, tc.want)
		}
	}

	for _, tc := range []struct {
		r    rune
		want bool
	}{
		{'`', false},
		{'a', true},
		{'z', true},
		{'{', false},
		{'@', false},
		{'A', true},
		{'Z', true},
		{'[', false},
	} {
		if got := isASCIILetter(tc.r); got != tc.want {
			t.Errorf("isASCIILetter(%q) = %v, want %v", tc.r, got, tc.want)
		}
	}

	for _, tc := range []struct {
		r    rune
		want bool
	}{
		{'/', false},
		{'0', true},
		{'9', true},
		{':', false},
		{'a', true},
		{'Z', true},
	} {
		if got := isASCIIAlnum(tc.r); got != tc.want {
			t.Errorf("isASCIIAlnum(%q) = %v, want %v", tc.r, got, tc.want)
		}
	}

	for _, tc := range []struct {
		r    rune
		want bool
	}{
		{'a', true},
		{'Z', true},
		{'0', true},
		{'_', true},
		{'/', true},
		{'.', true},
		{':', true},
		{'-', true},
		{' ', false},
		{'@', false},
		{'š', false},
	} {
		if got := isIdentRune(tc.r); got != tc.want {
			t.Errorf("isIdentRune(%q) = %v, want %v", tc.r, got, tc.want)
		}
	}

	for _, tc := range []struct {
		s    string
		want int
	}{
		{"", 0},
		{"123", 0},
		{"a", 1},
		{"`a{z@A[Z", 4},
	} {
		if got := asciiLetterCount(tc.s); got != tc.want {
			t.Errorf("asciiLetterCount(%q) = %d, want %d", tc.s, got, tc.want)
		}
	}

	for _, tc := range []struct {
		tok  string
		want bool
	}{
		{"foo/bar", true},
		{"foo_bar", true},
		{"a.b", true},
		{"0.9", true},
		{"a.0", true},
		{"0.a", true},
		{".a", false},
		{"a.", false},
		{"-.a", false},
		{"a.-", false},
		{"a..b", false},
		{"a0", true},
		{"a9", true},
		{"a-b", false},
		{"a:b", false},
		{"aA", true},
		{"zZ", true},
		{"Aa", false},
		{"AA", false},
		{"abc", false},
		{"a-", false},
		{"{A", false},
		{"`A", false},
		{"a[", false},
		{"a@", false},
	} {
		if got := isCodeToken(tc.tok); got != tc.want {
			t.Errorf("isCodeToken(%q) = %v, want %v", tc.tok, got, tc.want)
		}
	}
}
