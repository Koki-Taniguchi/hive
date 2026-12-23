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
		wantOK    bool
		checkable bool
	}{
		{"ja", "ja", true, true},
		{"JA", "ja", true, true},
		{"en", "en", true, true},
		{"zh", "zh", true, true},
		{"ko", "ko", true, true},
		{"es", "es", true, false},
		{"fr", "fr", true, false},
		{"de", "de", true, false},
		{"pt", "pt", true, false},
		{"none", "", false, false},
		{"", "", false, false},
		{"xx", "", false, false},
	} {
		got, ok := LanguageByCode(tc.code)
		if ok != tc.wantOK || got.Code != tc.wantCode || got.CheckableScript() != tc.checkable {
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
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.lang.Wrote(tc.text); got != tc.want {
				t.Fatalf("%s.Wrote(%q) = %v, want %v", tc.lang.Code, tc.text, got, tc.want)
			}
		})
	}
}
