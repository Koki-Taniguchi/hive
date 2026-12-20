package remote

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/policy"
)

// EnvLink is a one-way link to another environment (RMT-08). SecretID names
// the stored credential, never the credential itself.
type EnvLink struct {
	ID         string
	Name       string
	TargetURL  string
	SecretID   string
	Level      AccessLevel
	CreatedAt  time.Time
	LastUsedAt time.Time
	RevokedAt  time.Time
}

// Validate checks the fields a link needs before it is saved. Errors never
// echo the URL, which may carry credentials.
func (l EnvLink) Validate() error {
	switch {
	case strings.TrimSpace(l.ID) == "":
		return errors.New("remote: link id is required")
	case strings.TrimSpace(l.Name) == "":
		return errors.New("remote: link name is required")
	case l.Level != LevelReadOnly && l.Level != LevelStandard && l.Level != LevelFull:
		return fmt.Errorf("remote: unknown access level %q", l.Level)
	}
	u, err := url.Parse(l.TargetURL)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" {
		return errors.New("remote: link target must be an http or https URL")
	}
	return nil
}

// Active reports whether the link is unrevoked and used within SessionIdleExpiry.
func (l EnvLink) Active(now time.Time) bool {
	return idle(l.CreatedAt, l.LastUsedAt, l.RevokedAt, now) == nil
}

// AllowsOp reports whether the link level permits a host operation (RMT-09).
// A read-only link can only follow. It does not check Active.
func (l EnvLink) AllowsOp(op string) bool {
	scope, ok := ScopeForHostOp(op)
	if !ok {
		return false
	}
	switch l.Level {
	case LevelReadOnly:
		return scope == ScopeRead
	case LevelStandard:
		return scope == ScopeRead || scope == ScopeWrite
	case LevelFull:
		return true
	}
	return false
}

// CapPermission returns the mode a thread may run with across a link. The
// result never exceeds threadPerm: a standard link lowers Bypass to Auto and a
// full-access link keeps threadPerm (RMT-08). A read-only link runs nothing.
func CapPermission(level AccessLevel, threadPerm policy.Permission) (policy.Permission, error) {
	switch threadPerm {
	case "", policy.Default, policy.AcceptEdits, policy.WorkspaceWrite, policy.Auto, policy.Bypass:
	default:
		return "", fmt.Errorf("remote: unknown permission mode %q", threadPerm)
	}
	switch level {
	case LevelReadOnly:
		return "", ErrReadOnlyLink
	case LevelStandard:
		if threadPerm == policy.Bypass {
			return policy.Auto, nil
		}
		return threadPerm, nil
	case LevelFull:
		return threadPerm, nil
	}
	return "", fmt.Errorf("remote: unknown access level %q", level)
}
