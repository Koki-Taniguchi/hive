package remote

import (
	"slices"
	"time"
)

// Pairing is a one-time code that becomes a session on first exchange (RMT-03).
type Pairing struct {
	ID        string
	Label     string
	CodeHash  string
	Level     AccessLevel
	Scopes    []Scope
	CreatedAt time.Time
	ExpiresAt time.Time
	UsedAt    time.Time
	RevokedAt time.Time
}

// Active reports whether the code can still be exchanged. A pairing without
// an expiry has already expired.
func (p Pairing) Active(now time.Time) bool { return p.usable(now) == nil }

func (p Pairing) usable(now time.Time) error {
	switch {
	case !p.RevokedAt.IsZero():
		return ErrRevoked
	case !p.UsedAt.IsZero():
		return ErrPairingUsed
	case !now.Before(p.ExpiresAt):
		return ErrExpired
	}
	return nil
}

// ExchangePairing consumes the pairing that matches rawCode and returns it
// with UsedAt set. The caller stores it at idx before issuing a session, so the
// code cannot be exchanged twice. On error idx is -1.
func ExchangePairing(pairings []Pairing, rawCode string, now time.Time) (int, Pairing, error) {
	i := slices.IndexFunc(pairings, func(p Pairing) bool { return VerifySecret(rawCode, p.CodeHash) })
	if i < 0 {
		return -1, Pairing{}, ErrInvalidCredential
	}
	p := pairings[i]
	if err := p.usable(now); err != nil {
		return -1, Pairing{}, err
	}
	p.UsedAt = now
	return i, p, nil
}
