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
	var native, kana, other int
	countLatin := func(n int) {
		if l.Code == "en" {
			native += n
		} else {
			other += n
		}
	}
	for i := 0; i < len(text); {
		if text[i] == '`' {
			if end := asciiBacktickEnd(text, i); end > i {
				if asciiLetterCount(text[i+1:end]) > 0 {
					countLatin(1)
				}
				i = end + 1
				continue
			}
		}
		if isIdentByte(text[i]) {
			j := i
			for j < len(text) && isIdentByte(text[j]) {
				j++
			}
			tok := strings.TrimRight(text[i:j], ".:-")
			if letters := asciiLetterCount(tok); letters > 0 {
				if isCodeToken(tok) {
					countLatin(1)
				} else {
					countLatin(letters)
				}
			}
			i = j
			continue
		}
		r, size := utf8.DecodeRuneInString(text[i:])
		i += size
		switch {
		case r == 'ー':
			kana++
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
				kana++
			}
		case unicode.In(r, unicode.Hiragana, unicode.Katakana):
			kana++
			other++
		default:
			other++
		}
	}
	if native+other == 0 {
		return true // only symbols and numbers
	}
	switch l.Code {
	case "ja":
		return kana > 0 && native*3 >= other
	case "en":
		return native >= other*3
	case "zh":
		return kana == 0 && native > 0 && native*3 >= other
	}
	return native > 0 && native*3 >= other
}

func asciiBacktickEnd(s string, open int) int {
	for i := open + 1; i < len(s); i++ {
		b := s[i]
		if b == '`' {
			return i
		}
		if b == '\n' || b >= utf8.RuneSelf {
			return -1
		}
	}
	return -1
}

func isIdentByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' ||
		b == '_' || b == '/' || b == '.' || b == ':' || b == '-'
}

func asciiLetterCount(s string) int {
	n := 0
	for i := range len(s) {
		if s[i] >= 'a' && s[i] <= 'z' || s[i] >= 'A' && s[i] <= 'Z' {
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
		case b == '.' && i > 0 && i+1 < len(tok) && isASCIIAlnum(tok[i-1]) && isASCIIAlnum(tok[i+1]):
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

func isASCIIAlnum(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9'
}
