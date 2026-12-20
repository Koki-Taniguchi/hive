package remote

import (
	"slices"
	"time"
)

// Session is an issued token. Connecting with it authenticates the client,
// but each operation still needs a scope (NFR-07, RMT-11).
type Session struct {
	ID         string
	Label      string
	TokenHash  string
	Level      AccessLevel
	Scopes     []Scope
	CreatedAt  time.Time
	LastUsedAt time.Time
	RevokedAt  time.Time
}

// Active reports whether the session is unrevoked and used within SessionIdleExpiry.
func (s Session) Active(now time.Time) bool {
	return idle(s.CreatedAt, s.LastUsedAt, s.RevokedAt, now) == nil
}

// HasScope reports whether the session may act within required. A read-only
// session never exceeds ScopeRead whatever its list says, and a full-access
// session needs no list. A standard session holds the scopes in its list,
// where ScopeFull grants every scope and ScopeWrite implies ScopeRead.
// An unknown scope or level grants nothing.
func (s Session) HasScope(required Scope) bool {
	if !slices.Contains(scopes, required) {
		return false
	}
	switch s.Level {
	case LevelFull:
		return true
	case LevelReadOnly:
		return required == ScopeRead
	case LevelStandard:
		return slices.ContainsFunc(s.Scopes, func(have Scope) bool {
			return have == required || have == ScopeFull || have == ScopeWrite && required == ScopeRead
		})
	}
	return false
}

// VerifySession finds the session for rawToken and checks it may act within
// required. It returns the session with LastUsedAt set to now. The caller
// stores it at idx to keep the session from expiring while in use. On error
// idx is -1.
func VerifySession(sessions []Session, rawToken string, required Scope, now time.Time) (int, Session, error) {
	i := slices.IndexFunc(sessions, func(s Session) bool { return VerifySecret(rawToken, s.TokenHash) })
	if i < 0 {
		return -1, Session{}, ErrInvalidCredential
	}
	s := sessions[i]
	if err := idle(s.CreatedAt, s.LastUsedAt, s.RevokedAt, now); err != nil {
		return -1, Session{}, err
	}
	if !s.HasScope(required) {
		return -1, Session{}, ErrScopeDenied
	}
	s.LastUsedAt = now
	return i, s, nil
}

var hostOps = map[string]Scope{
	"list": ScopeRead, "show": ScopeRead, "status": ScopeRead, "context": ScopeRead, "follow": ScopeRead, "usage": ScopeRead,
	"models": ScopeRead, "notes": ScopeRead, "queue": ScopeRead, "inspect": ScopeRead, "server_status": ScopeRead,
	"send": ScopeWrite, "enqueue": ScopeWrite, "steer": ScopeWrite, "stop": ScopeWrite, "organize": ScopeWrite,
	"compact": ScopeWrite, "clear": ScopeWrite, "configure": ScopeWrite, "change_queue": ScopeWrite, "compare": ScopeWrite,
	"rewind": ScopeFiles, "move": ScopeFiles, "edit_note": ScopeFiles, "auto_memory": ScopeFiles, "server_shutdown": ScopeFull,
}

// ScopeForHostOp names the scope a host operation needs. An unknown
// operation has none, so callers must refuse it.
func ScopeForHostOp(op string) (Scope, bool) {
	s, ok := hostOps[op]
	return s, ok
}
