package remote

import (
	"errors"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

func TestHashSecretIsSHA256Hex(t *testing.T) {
	// sha256("abc")
	if got := HashSecret("abc"); got != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatal(got)
	}
}

func TestVerifySecret(t *testing.T) {
	hash := HashSecret("code")
	cases := []struct {
		raw, hash string
		want      bool
	}{
		{"code", hash, true},
		{"Code", hash, false},
		{"code", hash[:10], false},
		{"code", "", false},
		{"", HashSecret(""), false},
		{"", "", false},
	}
	for _, c := range cases {
		if got := VerifySecret(c.raw, c.hash); got != c.want {
			t.Errorf("VerifySecret(%q, %q) = %v", c.raw, c.hash, got)
		}
	}
}

func TestIdle(t *testing.T) {
	day := 24 * time.Hour
	cases := []struct {
		name                       string
		created, lastUsed, revoked time.Time
		now                        time.Time
		want                       error
	}{
		{"fresh", t0, time.Time{}, time.Time{}, t0, nil},
		{"counts from creation", t0, time.Time{}, time.Time{}, t0.Add(SessionIdleExpiry - time.Nanosecond), nil},
		{"expires at 30 days", t0, time.Time{}, time.Time{}, t0.Add(SessionIdleExpiry), ErrExpired},
		{"use extends", t0, t0.Add(20 * day), time.Time{}, t0.Add(40 * day), nil},
		{"idle after use", t0, t0.Add(20 * day), time.Time{}, t0.Add(50 * day), ErrExpired},
		{"no timestamps", time.Time{}, time.Time{}, time.Time{}, t0, ErrExpired},
		{"revoked", t0, t0, t0, t0, ErrRevoked},
	}
	for _, c := range cases {
		if got := idle(c.created, c.lastUsed, c.revoked, c.now); !errors.Is(got, c.want) || (got == nil) != (c.want == nil) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}
