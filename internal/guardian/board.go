// Package guardian implements a pure, concurrency-safe Persistent Shadow Guardian
// engine modeled on Codex guardian-v3 (Evidence Board + Persistent Shadow Reviewer).
package guardian

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

const (
	// ChannelUserInstructions holds explicit user instructions and constraints.
	ChannelUserInstructions = "user_instructions"
	// ChannelPolicyRules holds system or workspace policy rules.
	ChannelPolicyRules = "policy_rules"
	// ChannelPastVerdicts holds prior guardian review verdicts.
	ChannelPastVerdicts = "past_verdicts"

	// DefaultMaxBoardPosts bounds the number of retained posts in a Board.
	DefaultMaxBoardPosts = 256
	// DefaultMaxPostBytes bounds each post body in UTF-8 bytes.
	DefaultMaxPostBytes = 4096

	untrustedOpen  = "<untrusted_evidence>"
	untrustedClose = "</untrusted_evidence>"
)

var xmlEscaper = strings.NewReplacer(
	"&", "&amp;",
	"<", "&lt;",
	">", "&gt;",
)

var xmlUnescaper = strings.NewReplacer(
	"&gt;", ">",
	"&lt;", "<",
	"&amp;", "&",
)

// SanitizeText removes invalid UTF-8, control characters, and Unicode bidi
// control characters while preserving newline and tab (NFR-08).
func SanitizeText(raw string) string {
	raw = strings.ToValidUTF8(raw, "")
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	raw = strings.ReplaceAll(raw, "\r", "\n")
	return strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r)) {
			return -1
		}
		return r
	}, raw)
}

// SanitizeSingleLine sanitizes raw text, collapses line breaks and tabs into
// single spaces, trims surrounding whitespace, and bounds it to maxBytes UTF-8 bytes.
func SanitizeSingleLine(raw string, maxBytes int) string {
	clean := SanitizeText(raw)
	clean = strings.Join(strings.Fields(clean), " ")
	if maxBytes > 0 {
		clean, _ = TruncateUTF8(clean, maxBytes)
	}
	return clean
}

// TruncateUTF8 caps s to at most maxBytes bytes without splitting a multi-byte
// UTF-8 rune. It returns the resulting string and whether truncation occurred.
func TruncateUTF8(s string, maxBytes int) (string, bool) {
	if maxBytes <= 0 {
		if s == "" {
			return "", false
		}
		return "", true
	}
	if len(s) <= maxBytes {
		return s, false
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut], true
}

// WrapUntrusted sanitizes untrusted text, escapes XML metacharacters so it
// cannot close the wrapper, and encloses it in explicit untrusted delimiters (NFR-08).
func WrapUntrusted(raw string) string {
	return untrustedOpen + xmlEscaper.Replace(SanitizeText(raw)) + untrustedClose
}

// unwrapUntrusted reverses WrapUntrusted for internal deterministic inspection.
func unwrapUntrusted(framed string) string {
	inner := framed
	if strings.HasPrefix(inner, untrustedOpen) && strings.HasSuffix(inner, untrustedClose) {
		inner = inner[len(untrustedOpen) : len(inner)-len(untrustedClose)]
		inner = xmlUnescaper.Replace(inner)
	}
	return inner
}

// Post is an immutable evidence entry stored on a Board.
type Post struct {
	Ordinal   uint64 `json:"ordinal"`
	MessageID string `json:"message_id"`
	Channel   string `json:"channel"`
	Author    string `json:"author"`
	Body      string `json:"body"`
	Truncated bool   `json:"truncated,omitempty"`
}

// Board is a bounded, concurrency-safe evidence board partitioned by topic channel.
type Board struct {
	mu           sync.RWMutex
	maxPosts     int
	maxPostBytes int
	nextOrdinal  uint64
	posts        []Post
	byID         map[string]Post
}

// NewBoard creates a Board with default post count and byte bounds.
func NewBoard() *Board {
	return NewBoardWithLimits(DefaultMaxBoardPosts, DefaultMaxPostBytes)
}

// NewBoardWithLimits creates a Board with explicit bounds. Non-positive values
// fall back to defaults.
func NewBoardWithLimits(maxPosts, maxPostBytes int) *Board {
	if maxPosts <= 0 {
		maxPosts = DefaultMaxBoardPosts
	}
	if maxPostBytes <= 0 {
		maxPostBytes = DefaultMaxPostBytes
	}
	return &Board{
		maxPosts:     maxPosts,
		maxPostBytes: maxPostBytes,
		byID:         make(map[string]Post),
	}
}

// Post appends a sanitized, bounded post to the specified channel and returns it.
func (b *Board) Post(channel, author, body string) Post {
	ch := SanitizeSingleLine(channel, 128)
	if ch == "" {
		ch = "general"
	}
	au := SanitizeSingleLine(author, 128)
	if au == "" {
		au = "system"
	}
	cleanBody, truncated := TruncateUTF8(SanitizeText(body), b.maxPostBytes)

	b.mu.Lock()
	defer b.mu.Unlock()

	b.nextOrdinal++
	p := Post{
		Ordinal:   b.nextOrdinal,
		MessageID: fmt.Sprintf("msg-%d", b.nextOrdinal),
		Channel:   ch,
		Author:    au,
		Body:      cleanBody,
		Truncated: truncated,
	}
	b.posts = append(b.posts, p)
	b.byID[p.MessageID] = p

	if len(b.posts) > b.maxPosts {
		evict := len(b.posts) - b.maxPosts
		for _, old := range b.posts[:evict] {
			delete(b.byID, old.MessageID)
		}
		b.posts = append([]Post(nil), b.posts[evict:]...)
	}
	return p
}

// Channels returns the sorted list of distinct channels currently present on the board.
func (b *Board) Channels() []string {
	b.mu.RLock()
	defer b.mu.RUnlock()

	seen := make(map[string]struct{})
	for _, p := range b.posts {
		seen[p.Channel] = struct{}{}
	}
	out := make([]string, 0, len(seen))
	for ch := range seen {
		out = append(out, ch)
	}
	slices.Sort(out)
	return out
}

// Read returns the post with the given messageID if still retained on the board.
func (b *Board) Read(messageID string) (Post, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()

	p, ok := b.byID[messageID]
	return p, ok
}

// Search returns posts matching channel (empty matches all channels) whose Body
// contains query (case-insensitive; empty matches all). Results are returned
// newest-first and capped at limit when limit > 0.
func (b *Board) Search(channel, query string, limit int) []Post {
	b.mu.RLock()
	defer b.mu.RUnlock()

	ch := strings.TrimSpace(channel)
	q := strings.ToLower(strings.TrimSpace(query))

	var out []Post
	for _, p := range slices.Backward(b.posts) {
		if ch != "" && p.Channel != ch {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(p.Body), q) {
			continue
		}
		out = append(out, p)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}

// Snapshot returns up to maxPosts most recent posts for channel (empty matches
// all channels) in chronological (oldest-to-newest) order. Non-positive maxPosts
// returns all matching posts.
func (b *Board) Snapshot(channel string, maxPosts int) []Post {
	b.mu.RLock()
	defer b.mu.RUnlock()

	ch := strings.TrimSpace(channel)
	var matched []Post
	for _, p := range b.posts {
		if ch != "" && p.Channel != ch {
			continue
		}
		matched = append(matched, p)
	}
	if maxPosts > 0 && len(matched) > maxPosts {
		matched = matched[len(matched)-maxPosts:]
	}
	return slices.Clone(matched)
}

// Len returns the number of posts currently retained on the board.
func (b *Board) Len() int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return len(b.posts)
}
