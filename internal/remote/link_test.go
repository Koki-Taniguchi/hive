package remote

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/policy"
)

func TestEnvLinkValidate(t *testing.T) {
	good := EnvLink{ID: "l1", Name: "build box", TargetURL: "https://box.example:8443/hive", Level: LevelStandard}
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	plain := good
	plain.TargetURL = "HTTP://10.0.0.2"
	if err := plain.Validate(); err != nil {
		t.Fatal(err)
	}
	cases := []func(*EnvLink){
		func(l *EnvLink) { l.ID = " " },
		func(l *EnvLink) { l.Name = "" },
		func(l *EnvLink) { l.Level = "" },
		func(l *EnvLink) { l.Level = "admin" },
		func(l *EnvLink) { l.TargetURL = "" },
		func(l *EnvLink) { l.TargetURL = "ftp://box.example" },
		func(l *EnvLink) { l.TargetURL = "box.example:8443" },
		func(l *EnvLink) { l.TargetURL = "https://" },
		func(l *EnvLink) { l.TargetURL = "https://:443" },
		func(l *EnvLink) { l.TargetURL = "https://user:secret@%zz" },
	}
	for i, change := range cases {
		l := good
		change(&l)
		err := l.Validate()
		if err == nil {
			t.Errorf("case %d: %+v must be rejected", i, l)
		} else if strings.Contains(err.Error(), "secret") {
			t.Errorf("case %d: error leaks the URL: %v", i, err)
		}
	}
}

func TestEnvLinkActive(t *testing.T) {
	l := EnvLink{CreatedAt: t0, LastUsedAt: t0}
	if !l.Active(t0) || l.Active(t0.Add(SessionIdleExpiry)) {
		t.Fatal("link must expire after 30 idle days")
	}
	l.RevokedAt = t0
	if l.Active(t0) {
		t.Fatal("revoked link must not be active")
	}
}

func TestEnvLinkAllowsOp(t *testing.T) {
	want := map[AccessLevel][]Scope{
		LevelReadOnly: {ScopeRead},
		LevelStandard: {ScopeRead, ScopeWrite},
		LevelFull:     {ScopeRead, ScopeWrite, ScopeFiles, ScopeFull},
		"":            nil,
		"admin":       nil,
	}
	for level, allowed := range want {
		l := EnvLink{Level: level}
		for op, scope := range hostOps {
			if got := l.AllowsOp(op); got != slices.Contains(allowed, scope) {
				t.Errorf("%s AllowsOp(%s) = %v", level, op, got)
			}
		}
		if l.AllowsOp("unknown") {
			t.Errorf("%s must refuse an unknown op", level)
		}
	}
}

func TestCapPermission(t *testing.T) {
	modes := []policy.Permission{"", policy.Default, policy.AcceptEdits, policy.WorkspaceWrite, policy.Auto, policy.Bypass}
	for _, mode := range modes {
		if got, err := CapPermission(LevelReadOnly, mode); !errors.Is(err, ErrReadOnlyLink) || got != "" {
			t.Errorf("read_only %q: got %q %v", mode, got, err)
		}
		want := mode
		if mode == policy.Bypass {
			want = policy.Auto
		}
		if got, err := CapPermission(LevelStandard, mode); err != nil || got != want {
			t.Errorf("standard %q: got %q %v, want %q", mode, got, err, want)
		}
		if got, err := CapPermission(LevelFull, mode); err != nil || got != mode {
			t.Errorf("full_access %q: got %q %v", mode, got, err)
		}
		if got, err := CapPermission("admin", mode); err == nil || got != "" {
			t.Errorf("unknown level %q: got %q %v", mode, got, err)
		}
	}
	for _, level := range []AccessLevel{LevelReadOnly, LevelStandard, LevelFull} {
		if got, err := CapPermission(level, "plan"); err == nil || got != "" {
			t.Errorf("%s unknown mode: got %q %v", level, got, err)
		}
	}
}

// The result never grants more than the thread's own mode (RMT-08).
func TestCapPermissionNeverEscalates(t *testing.T) {
	order := []policy.Permission{"", policy.Default, policy.AcceptEdits, policy.WorkspaceWrite, policy.Auto, policy.Bypass}
	strength := func(p policy.Permission) int { return max(slices.Index(order, p), 1) }
	for _, level := range []AccessLevel{LevelStandard, LevelFull} {
		for _, mode := range order {
			got, err := CapPermission(level, mode)
			if err != nil || strength(got) > strength(mode) {
				t.Errorf("%s %q escalated to %q (%v)", level, mode, got, err)
			}
		}
	}
}
