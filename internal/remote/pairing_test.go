package remote

import (
	"errors"
	"slices"
	"testing"
	"time"
)

func pairing(code string) Pairing {
	return Pairing{ID: "p-" + code, CodeHash: HashSecret(code), Level: LevelStandard, Scopes: []Scope{ScopeWrite}, CreatedAt: t0, ExpiresAt: t0.Add(DefaultPairingTTL)}
}

func TestPairingActive(t *testing.T) {
	p := pairing("c")
	if !p.Active(t0) || !p.Active(t0.Add(DefaultPairingTTL-time.Nanosecond)) || p.Active(t0.Add(DefaultPairingTTL)) {
		t.Fatal("pairing must be active until ExpiresAt only")
	}
	used, revoked, forever := p, p, p
	used.UsedAt = t0
	revoked.RevokedAt = t0
	forever.ExpiresAt = time.Time{}
	for _, q := range []Pairing{used, revoked, forever} {
		if q.Active(t0) {
			t.Errorf("%+v must not be active", q)
		}
	}
}

func TestExchangePairingConsumesTheMatchingCode(t *testing.T) {
	list := []Pairing{pairing("a"), pairing("b")}
	before := slices.Clone(list)
	now := t0.Add(time.Minute)
	i, p, err := ExchangePairing(list, "b", now)
	if err != nil || i != 1 || p.ID != "p-b" || !p.UsedAt.Equal(now) || p.Level != LevelStandard {
		t.Fatalf("got %d %+v %v", i, p, err)
	}
	if !slices.EqualFunc(list, before, func(a, b Pairing) bool { return a.UsedAt.Equal(b.UsedAt) }) {
		t.Fatal("input must not be modified")
	}
	list[i] = p
	if _, _, err := ExchangePairing(list, "b", now); !errors.Is(err, ErrPairingUsed) {
		t.Fatalf("second exchange: %v", err)
	}
}

func TestExchangePairingRejects(t *testing.T) {
	used, revoked := pairing("used"), pairing("revoked")
	used.UsedAt = t0
	revoked.RevokedAt = t0
	list := []Pairing{pairing("ok"), used, revoked, {CodeHash: ""}}
	cases := []struct {
		code string
		now  time.Time
		want error
	}{
		{"wrong", t0, ErrInvalidCredential},
		{"", t0, ErrInvalidCredential},
		{"ok", t0.Add(DefaultPairingTTL), ErrExpired},
		{"used", t0, ErrPairingUsed},
		{"revoked", t0, ErrRevoked},
	}
	for _, c := range cases {
		i, p, err := ExchangePairing(list, c.code, c.now)
		if !errors.Is(err, c.want) || i != -1 || p.ID != "" {
			t.Errorf("%q: got %d %+v %v, want %v", c.code, i, p, err, c.want)
		}
	}
}
