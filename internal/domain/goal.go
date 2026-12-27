package domain

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxGoalBytes bounds a pinned goal, which is sent again with every shadow turn.
const MaxGoalBytes = 2048

var ErrGoalChanged = errors.New("goal changed; read its current revision before editing")

// ValidateGoal accepts an empty goal, which means that none is pinned.
func ValidateGoal(text string) error {
	if text == "" {
		return nil
	}
	switch {
	case len(text) > MaxGoalBytes:
		return fmt.Errorf("goal exceeds %d bytes", MaxGoalBytes)
	case !utf8.ValidString(text):
		return errors.New("goal must be UTF-8 text")
	case strings.TrimSpace(text) == "":
		return errors.New("goal is blank")
	case strings.IndexFunc(text, unsafeGoalRune) >= 0:
		return errors.New("goal must be one line without control or bidirectional characters")
	case ContainsSecret(text):
		return errors.New("goal appears to contain a credential; remove it and try again")
	}
	return nil
}

func unsafeGoalRune(r rune) bool {
	return unicode.IsControl(r) || unicode.In(r, unicode.Bidi_Control, unicode.Zl, unicode.Zp)
}

var (
	secretBlock = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY|://[^/\s:@]*:[^/\s@]+@|(?i:passw(?:or)?d|secret)=[!-~]{8,}`)
	// Header values and recognizable key formats need not contain any digits.
	// The word boundary also matches Proxy-Authorization and Set-Cookie.
	secretHeader = regexp.MustCompile(`(?i)\b(?:authorization["']?[ \t]*[:=：＝][ \t]*["']?(?:basic|bearer|token|digest|api-?key|negotiate|aws4-hmac-sha256)[ \t]+["']?[\w.~+/=-]+` +
		`|(?:x-api-key|x-auth-token|private-token)["']?[ \t]*[:=][ \t]*["']?[\w.~+/=-]+` +
		`|cookie["']?[ \t]*[:=][ \t]*["']?[ \t]*[^\s=;,]+[ \t]*=)`)
	basicAuth     = regexp.MustCompile(`(?i)\bbasic[ \t]+["']?([a-z0-9+/]{2,})`)
	secretToken   = regexp.MustCompile(`\b(?:sk-(?:proj-|svcacct-|ant-)[\w-]{16,}|sk-\w{16,}|[sr]k_(?:live|test)_\w{16,}|gh[pousr]_\w{20,}|github_pat_\w{20,}|glpat-[\w-]{16,}|npm_\w{30,}|xox[a-z]-[\w-]{10,}|A(?:KIA|SIA)[0-9A-Z]{16}|AIza[\w-]{30,}|eyJ[\w-]{10,}\.[\w-]{10,}|(?i:bearer)[ \t]+\w{16,})`)
	possibleToken = regexp.MustCompile(`\b(?:sk-[\w-]{16,}|(?i:bearer)\s+[\w.~+/=-]{16,})`)
	secretValue   = regexp.MustCompile(`(?i)(?:passw(?:or)?d|passphrase|secret|token|credentials?|api[ _-]?key|access[ _-]?key|private[ _-]?key|secret[ _-]?key|パスワード|トークン|シークレット|APIキー)["']?\s*([:=：＝])\s*(?:(["']?)([!#-&(-+\--:<-~]{4,})|("(?:\\.|[^"\n]){4,}|'(?:\\.|[^'\n]){4,}))`)
	secretWord    = regexp.MustCompile(`[\w+=-]{32,}`)
)

// ContainsSecret recognizes obvious raw credentials, not words about them. It
// reduces accidental exposure and cannot prove that arbitrary prose is safe.
func ContainsSecret(text string) bool {
	// Invisible characters can separate a label from its value. Terminal
	// output has already replaced some of them with U+FFFD.
	plain := strings.Map(func(r rune) rune {
		if r == unicode.ReplacementChar || unicode.Is(unicode.Cf, r) || unicode.IsControl(r) && !unicode.IsSpace(r) {
			return -1
		}
		return r
	}, text)
	return slices.ContainsFunc(slices.Compact([]string{text, plain}), containsSecret)
}

func containsSecret(text string) bool {
	if secretBlock.MatchString(text) || secretHeader.MatchString(text) || secretToken.MatchString(text) {
		return true
	}
	// Without a header name, distinguish an encoded user:password from
	// ordinary text about Basic authentication. The match omits padding.
	for _, v := range basicAuth.FindAllStringSubmatch(text, -1) {
		if raw, err := base64.RawStdEncoding.DecodeString(v[1]); err == nil && bytes.IndexByte(raw, ':') >= 0 {
			return true
		}
	}
	// Hyphenated prose can start with "sk-" or follow the word "Bearer".
	for _, v := range possibleToken.FindAllString(text, -1) {
		if _, digits := characterMix(v); digits > 0 {
			return true
		}
	}
	for _, v := range secretValue.FindAllStringSubmatch(text, -1) {
		// Assignments and quoted literals are stronger signals than headings
		// such as "token: rotation bug".
		if v[2] != "" || v[4] != "" || (v[1] == "=" || v[1] == "＝") && v[3][0] != '=' {
			return true
		}
		if letters, digits := characterMix(v[3]); len(v[3]) >= 6 && letters > 0 && digits > 0 {
			return true
		}
	}
	// A mixed-case word with several digits is a key. A commit hash is not.
	for _, v := range secretWord.FindAllString(text, -1) {
		if _, digits := characterMix(v); digits >= 4 && strings.ToLower(v) != v && strings.ToUpper(v) != v {
			return true
		}
	}
	return false
}

func characterMix(s string) (letters, digits int) {
	for _, r := range s {
		switch {
		case unicode.IsLetter(r):
			letters++
		case unicode.IsDigit(r):
			digits++
		}
	}
	return letters, digits
}

// PinGoal replaces the goal. The revision only moves forward, so an edit
// prepared against an earlier goal can never match again.
func (t *Thread) PinGoal(text string) {
	t.Goal = strings.TrimSpace(text)
	t.GoalAuto, t.GoalCleared = false, t.Goal == ""
	t.GoalProposal, t.GoalReason = "", ""
	t.GoalRevision++
}

// GoalPending reports a proposal that waits for the user. An automatic goal
// follows the conversation without one.
func (t Thread) GoalPending() bool { return t.GoalProposal != "" && !t.GoalAuto }

// ApplyGoalDraft creates or updates an automatic goal. Only the user may
// replace a goal that they set or accepted.
func (t *Thread) ApplyGoalDraft(goal, reason string) bool {
	if t.GoalCleared || t.GoalPending() || goal == "" || ValidateGoal(goal) != nil || ValidateGoal(reason) != nil {
		return false
	}
	goal = strings.TrimSpace(goal)
	if t.Goal == "" {
		t.PinGoal(goal)
		t.GoalAuto = true
		return true
	}
	reason = strings.TrimSpace(reason)
	if goal == t.Goal || reason == "" {
		return false
	}
	if t.GoalAuto {
		t.PinGoal(goal)
		t.GoalAuto = true
		return true
	}
	t.changeProposal(goal, reason)
	return true
}

// Proposal edits leave the active reminder unchanged. Preserve native reuse
// only if the session already received that exact goal.
func (t *Thread) changeProposal(goal, reason string) {
	if t.GoalDelivered != 0 && t.GoalDelivered == t.GoalRevision {
		t.GoalDelivered++
	}
	t.GoalProposal, t.GoalReason = goal, reason
	t.GoalRevision++
}

func (t *Thread) ResolveGoal(accept bool, expected uint64) error {
	if t.GoalRevision != expected || t.GoalProposal == "" {
		return ErrGoalChanged
	}
	if accept {
		if err := ValidateGoal(t.GoalProposal); err != nil {
			return err
		}
		t.PinGoal(t.GoalProposal)
	} else {
		t.changeProposal("", "")
	}
	return nil
}

// DropGoal forgets the goal when a conversation starts over.
func (t *Thread) DropGoal() {
	if t.Goal != "" || t.GoalCleared || t.GoalProposal != "" {
		t.PinGoal("")
		t.GoalCleared = false
	}
	t.GoalDelivered = 0
}

// ShadowGoal returns the revision a turn has to deliver, or zero for none.
func (t Thread) ShadowGoal(shadow bool) uint64 {
	if !shadow || t.Goal == "" {
		return 0
	}
	return t.GoalRevision
}
