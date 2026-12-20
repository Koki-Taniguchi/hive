// Package remote decides who may reach this environment from another machine
// and what they may do there: one-time pairing codes, scoped sessions,
// environment links and the choice among several routes to one machine.
// It performs no I/O. Callers persist the values it returns, and raw codes
// and tokens never appear in its errors.
package remote

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"time"
)

const (
	// SessionIdleExpiry ends a session or link unused for 30 days (RMT-03, RMT-08).
	SessionIdleExpiry = 30 * 24 * time.Hour
	// DefaultPairingTTL bounds how long an unused pairing code stays valid.
	DefaultPairingTTL = 10 * time.Minute
)

// AccessLevel is the coarse authority of a pairing, session or link.
type AccessLevel string

const (
	LevelReadOnly AccessLevel = "read_only"
	LevelStandard AccessLevel = "standard"
	LevelFull     AccessLevel = "full_access"
)

// Scope narrows what a session token may do (RMT-11).
type Scope string

const (
	ScopeRead     Scope = "read"
	ScopeWrite    Scope = "write"
	ScopeSCM      Scope = "scm"
	ScopeFiles    Scope = "files"
	ScopeTerminal Scope = "terminal"
	ScopeFull     Scope = "full_access"
)

var scopes = []Scope{ScopeRead, ScopeWrite, ScopeSCM, ScopeFiles, ScopeTerminal, ScopeFull}

var (
	ErrInvalidCredential = errors.New("remote: invalid credential")
	ErrExpired           = errors.New("remote: credential expired")
	ErrRevoked           = errors.New("remote: credential revoked")
	ErrPairingUsed       = errors.New("remote: pairing code already used")
	ErrScopeDenied       = errors.New("remote: scope not granted")
	ErrReadOnlyLink      = errors.New("remote: link is read-only")
)

// HashSecret returns the hex SHA-256 digest stored in place of a raw code or token.
func HashSecret(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// VerifySecret compares in constant time. An empty secret never verifies.
func VerifySecret(raw, hash string) bool {
	return raw != "" && subtle.ConstantTimeCompare([]byte(HashSecret(raw)), []byte(hash)) == 1
}

// idle reports why a session or link stopped being usable. Without a recorded
// use, the idle period counts from creation; with neither, it has expired.
func idle(created, lastUsed, revoked, now time.Time) error {
	if !revoked.IsZero() {
		return ErrRevoked
	}
	if lastUsed.IsZero() {
		lastUsed = created
	}
	if now.Sub(lastUsed) >= SessionIdleExpiry {
		return ErrExpired
	}
	return nil
}
