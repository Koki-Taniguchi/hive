package domain

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Language is one that reasoning can be translated into.
type Language struct {
	Code, Name string
	// scripts identifies text already in the language. It is nil when the
	// script cannot tell the language apart from English.
	scripts []*unicode.RangeTable
}

var languages = []Language{
	{"ja", "Japanese", []*unicode.RangeTable{unicode.Hiragana, unicode.Katakana, unicode.Han}},
	{"en", "English", []*unicode.RangeTable{unicode.Latin}},
	{"zh", "Simplified Chinese", []*unicode.RangeTable{unicode.Han}},
	{"ko", "Korean", []*unicode.RangeTable{unicode.Hangul}},
	{"es", "Spanish", nil},
	{"fr", "French", nil},
	{"de", "German", nil},
	{"pt", "Portuguese", nil},
}

func Languages() []Language { return append([]Language(nil), languages...) }

func LanguageByCode(code string) (Language, bool) {
	code = strings.ToLower(code)
	for _, l := range languages {
		if l.Code == code {
			return l, true
		}
	}
	return Language{}, false
}

// CheckableScript reports whether the language's script can distinguish it
// from English.
func (l Language) CheckableScript() bool { return len(l.scripts) > 0 }

// Wrote reports that text needs no translation. Reasoning in any language is
// full of paths and Latin identifiers, so code tokens count as a single Latin
// letter rather than dominating the script ratio.
func (l Language) Wrote(text string) bool {
	var native, other int
	var hasKana bool
	countLatin := func(n int) {
		if l.Code == "en" {
			native += n
		} else {
			other += n
		}
	}
	var tok []byte
	flushIdent := func() {
		s := string(tok)
		tok = tok[:0]
		if letters := asciiLetterCount(s); letters > 0 {
			if isCodeToken(s) {
				countLatin(1)
			} else {
				countLatin(letters)
			}
		}
	}
	open := false
	parts := strings.Split(text, "`")
	for i, part := range parts {
		if open && i < len(parts)-1 && isASCIIInline(part) {
			if asciiLetterCount(part) > 0 {
				countLatin(1)
			}
			open = false
			continue
		}
		open = true
		for _, r := range part {
			if isIdentRune(r) {
				tok = append(tok, byte(r))
				continue
			}
			flushIdent()
			switch {
			case r == 'ー':
				hasKana = true
				if l.Code == "ja" {
					native++
				} else {
					other++
				}
			case r == '々':
				if l.Code == "ja" || l.Code == "zh" {
					native++
				} else {
					other++
				}
			case !unicode.IsLetter(r):
			case unicode.In(r, l.scripts...):
				native++
				if unicode.In(r, unicode.Hiragana, unicode.Katakana) {
					hasKana = true
				}
			case unicode.In(r, unicode.Hiragana, unicode.Katakana):
				hasKana = true
				other++
			default:
				other++
			}
		}
		flushIdent()
	}
	if native+other == 0 {
		return true // only symbols and numbers
	}
	switch l.Code {
	case "ja":
		return hasKana && native*3 >= other
	case "en":
		return native >= other*3
	case "zh":
		return !hasKana && native*3 >= other
	}
	return native*3 >= other
}

func isASCIIInline(s string) bool {
	for i := range len(s) {
		if s[i] == '\n' || s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

func isASCIILetter(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
}

func isASCIIAlnum(r rune) bool {
	return isASCIILetter(r) || r >= '0' && r <= '9'
}

func isIdentRune(r rune) bool {
	return isASCIIAlnum(r) || r == '_' || r == '/' || r == '.' || r == ':' || r == '-'
}

func asciiLetterCount(s string) int {
	n := 0
	for i := range len(s) {
		if isASCIILetter(rune(s[i])) {
			n++
		}
	}
	return n
}

func isCodeToken(tok string) bool {
	var seenLower, hasDigit bool
	for i := range len(tok) {
		b := tok[i]
		switch {
		case b == '/' || b == '_':
			return true
		case b == '.' && i > 0 && i+1 < len(tok) && isASCIIAlnum(rune(tok[i-1])) && isASCIIAlnum(rune(tok[i+1])):
			return true
		case b >= '0' && b <= '9':
			hasDigit = true
		case b >= 'a' && b <= 'z':
			seenLower = true
		case b >= 'A' && b <= 'Z':
			if seenLower {
				return true
			}
		}
	}
	return hasDigit
}
