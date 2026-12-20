package remote

import (
	"errors"
	"slices"
	"testing"
	"time"
)

func TestSessionActive(t *testing.T) {
	s := Session{CreatedAt: t0}
	if !s.Active(t0) || s.Active(t0.Add(SessionIdleExpiry)) {
		t.Fatal("idle expiry from creation")
	}
	s.LastUsedAt = t0.Add(SessionIdleExpiry)
	if !s.Active(t0.Add(SessionIdleExpiry)) {
		t.Fatal("use must extend the session")
	}
	s.RevokedAt = t0
	if s.Active(t0) {
		t.Fatal("revoked session must not be active")
	}
}

func TestHasScope(t *testing.T) {
	all := []Scope{ScopeRead, ScopeWrite, ScopeSCM, ScopeFiles, ScopeTerminal, ScopeFull}
	cases := []struct {
		level  AccessLevel
		scopes []Scope
		want   []Scope
	}{
		{LevelFull, nil, all},
		{LevelReadOnly, nil, []Scope{ScopeRead}},
		// The level is a ceiling for read-only sessions.
		{LevelReadOnly, []Scope{ScopeFull, ScopeWrite, ScopeTerminal}, []Scope{ScopeRead}},
		{LevelStandard, nil, nil},
		{LevelStandard, []Scope{ScopeRead}, []Scope{ScopeRead}},
		{LevelStandard, []Scope{ScopeWrite}, []Scope{ScopeRead, ScopeWrite}},
		{LevelStandard, []Scope{ScopeSCM, ScopeTerminal}, []Scope{ScopeSCM, ScopeTerminal}},
		{LevelStandard, []Scope{ScopeFiles}, []Scope{ScopeFiles}},
		{LevelStandard, []Scope{ScopeFull}, all},
		{"", []Scope{ScopeFull}, nil},
		{"admin", all, nil},
	}
	for _, c := range cases {
		s := Session{Level: c.level, Scopes: c.scopes}
		for _, required := range all {
			if got := s.HasScope(required); got != slices.Contains(c.want, required) {
				t.Errorf("%s %v HasScope(%s) = %v", c.level, c.scopes, required, got)
			}
		}
		if s.HasScope("") || s.HasScope("admin") {
			t.Errorf("%s %v must not grant an unknown scope", c.level, c.scopes)
		}
	}
}

func TestVerifySession(t *testing.T) {
	ok := Session{ID: "s1", TokenHash: HashSecret("t1"), Level: LevelStandard, Scopes: []Scope{ScopeWrite}, CreatedAt: t0}
	old := Session{ID: "s2", TokenHash: HashSecret("t2"), Level: LevelFull, CreatedAt: t0, LastUsedAt: t0}
	revoked := Session{ID: "s3", TokenHash: HashSecret("t3"), Level: LevelFull, CreatedAt: t0, RevokedAt: t0}
	list := []Session{ok, old, revoked}
	before := slices.Clone(list)

	now := t0.Add(time.Hour)
	i, s, err := VerifySession(list, "t1", ScopeRead, now)
	if err != nil || i != 0 || s.ID != "s1" || !s.LastUsedAt.Equal(now) {
		t.Fatalf("got %d %+v %v", i, s, err)
	}
	if !list[0].LastUsedAt.Equal(before[0].LastUsedAt) {
		t.Fatal("input must not be modified")
	}

	cases := []struct {
		token    string
		required Scope
		now      time.Time
		want     error
	}{
		{"nope", ScopeRead, now, ErrInvalidCredential},
		{"", ScopeRead, now, ErrInvalidCredential},
		{"t1", ScopeTerminal, now, ErrScopeDenied},
		{"t1", "", now, ErrScopeDenied},
		{"t2", ScopeRead, t0.Add(SessionIdleExpiry), ErrExpired},
		{"t3", ScopeRead, now, ErrRevoked},
	}
	for _, c := range cases {
		i, s, err := VerifySession(list, c.token, c.required, c.now)
		if !errors.Is(err, c.want) || i != -1 || s.ID != "" {
			t.Errorf("%q %s: got %d %+v %v, want %v", c.token, c.required, i, s, err, c.want)
		}
	}
}

func TestScopeForHostOp(t *testing.T) {
	want := map[Scope][]string{
		ScopeRead:  {"list", "show", "status", "context", "follow", "usage", "models", "notes", "queue", "inspect", "server_status"},
		ScopeWrite: {"send", "enqueue", "steer", "stop", "organize", "compact", "clear", "configure", "change_queue", "compare"},
		ScopeFiles: {"rewind", "move", "edit_note", "auto_memory"},
		ScopeFull:  {"server_shutdown"},
	}
	n := 0
	for scope, ops := range want {
		for _, op := range ops {
			n++
			if got, ok := ScopeForHostOp(op); !ok || got != scope {
				t.Errorf("%s: got %q %v, want %q", op, got, ok, scope)
			}
		}
	}
	if n != len(hostOps) {
		t.Fatalf("hostOps has %d entries, test covers %d", len(hostOps), n)
	}
	for _, op := range []string{"", "List", "shutdown", "delete"} {
		if got, ok := ScopeForHostOp(op); ok || got != "" {
			t.Errorf("%q: got %q %v", op, got, ok)
		}
	}
}
