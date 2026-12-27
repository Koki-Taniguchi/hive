package memory

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
)

var (
	// format finds private keys and the tokens of well-known services.
	format = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY|` +
		`\b(?:sk-[A-Za-z0-9_-]{16,}|gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|glpat-[A-Za-z0-9_-]{16,}|(?:AKIA|ASIA)[0-9A-Z]{16}|` +
		`xox[baprs]-[A-Za-z0-9-]{10,}|AIza[A-Za-z0-9_-]{20,}|npm_[A-Za-z0-9]{20,}|eyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,})`)
	// sent finds the password of a URL and the value of an authorization header.
	sent = regexp.MustCompile("(?i)\\b[a-z][a-z0-9+.-]*://[^/\\s:@]*:([^/\\s@]+)@|" +
		"\\bauthorization[\"'`*]*\\s*[:=：]\\s*[\"'`]?(?:basic\\s+([a-z0-9+/=_-]{4,})|(?:bearer|token)\\s+([!#-&(-+\\--:<-_a-~]{8,}))")
	// labeled finds "password: x", "API_TOKEN=x" and "トークンは x" up to the first
	// character of x, which run completes. Its groups are a password label, the
	// rest of the name, the separator and a quote.
	labeled = regexp.MustCompile("(?i)(?:(password|passwd|passphrase|\\botp\\b|パスワード|パスフレーズ|暗証番号|認証コード)|" +
		"(?:token|secret|credential|cookie|(?:api|access|private)[ _-]?key|トークン|シークレット|秘密鍵|(?:api|アクセス) ?キー))" +
		"([a-z0-9_-]*)[\"'`*」]*\\s*(?:[(（][^)）\\n]{0,40}[)）]\\s*)?([:=：]|は|\\bis\\b)\\s*([\"'`*「]*)[!#-&(-+\\--:<-_a-~]")
	run    = regexp.MustCompile(`^[!#-&(-+\--:<-_a-~]+`)
	bearer = regexp.MustCompile(`(?i)\bbearer\s+([a-z0-9._~+/=-]{16,})`)
	long   = regexp.MustCompile(`[A-Za-z0-9_+=-]{32,}`)
	digit  = regexp.MustCompile(`\d`)
	word   = regexp.MustCompile(`^[!-~]+$`)

	// A placeholder, a variable, a path, a date or the name of a method or product.
	ordinary = regexp.MustCompile(`(?i)^(?:[<{\[*/~.%=]|\$[a-z_{(]|your\b|auth|\d{4}-\d\d|1password|argon2|bcrypt|scrypt|pbkdf2|md5|sha-?\d|[hre]s\d{3}|base64|oauth2)`)
	// A part of a name, such as "prod", "db1" or "2026".
	namePart = regexp.MustCompile(`^(?:[A-Za-z]*\d{0,2}|\d+)$`)
)

// SecretNote also finds a note such as DB_PASSWORD whose text is the password.
func SecretNote(name, text string) bool {
	if text = strings.TrimSpace(text); word.MatchString(text) {
		return Secret(name + "=" + text)
	}
	return Secret(name + ": " + text)
}

// Secret reports text that seems to contain a credential itself. A note may
// talk about tokens, URLs, IDs and paths. It reduces accidental retention and
// does not guarantee that a note is safe to share with another provider.
func Secret(s string) bool {
	if format.MatchString(s) {
		return true
	}
	for _, m := range sent.FindAllStringSubmatch(s, -1) {
		if !ordinary.MatchString(m[1] + m[2] + m[3]) {
			return true
		}
	}
	if labeledSecret(s) {
		return true
	}
	for _, m := range bearer.FindAllStringSubmatch(s, -1) {
		if v := m[1]; !ordinary.MatchString(v) && !isName(v) {
			return true
		}
	}
	for _, run := range long.FindAllString(s, -1) {
		// Hashes, UUIDs and most identifiers use a single case or few digits.
		if slices.ContainsFunc(parts(run), func(part string) bool {
			return len(part) >= 12 && len(digit.FindAllString(part, 4)) == 4 && strings.ToLower(part) != part && strings.ToUpper(part) != part
		}) {
			return true
		}
	}
	return false
}

// maxValue bounds the time spent on one value. Nothing but a path or a
// credential fills it without a space.
const maxValue = 1024

func labeledSecret(s string) bool {
	m := labeled.FindStringSubmatch(s)
	if m == nil {
		return false
	}
	rest := s[labeled.FindStringIndex(s)[1]-1:] // the value can be another label
	long := run.FindString(rest[:min(len(rest), maxValue)])
	value := strings.TrimRight(long, ".)]}*")
	if !ordinary.MatchString(value) && (len(long) == maxValue || assigned(m[1] != "", m[2] == "", m[3] == "=", m[4] != "", value)) {
		return true
	}
	return labeledSecret(rest)
}

// assigned judges a value by its label. People choose passwords that look like
// words, but "password: required" describes one. In "password_policy=strict"
// the label is only a part of the name.
func assigned(password, whole, equals, quoted bool, value string) bool {
	switch {
	case len(value) >= 8 && !isName(value):
		return true
	case password:
		return len(value) >= 4 && (strings.ContainsAny(value, "0123456789!@#$%^&+=?") || whole && (equals || quoted))
	default:
		return len(value) >= 8 && whole && equals
	}
}

func parts(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

func isName(value string) bool {
	return !slices.ContainsFunc(parts(value), func(part string) bool { return !namePart.MatchString(part) })
}
