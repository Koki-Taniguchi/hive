package policy

import (
	_ "embed"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/testprop"
)

func TestSupportedNativePermissionModes(t *testing.T) {
	for name, want := range map[string][]Permission{
		"codex": {Default, WorkspaceWrite, Auto, Bypass}, "claude": {Default, AcceptEdits, Auto, Bypass},
		"agy": {Default, Auto, Bypass}, "pi": {Default, Bypass}, "antigravity": {Default, Auto, Bypass}, "other": {Default},
	} {
		if !slices.Equal(Permissions(name), want) {
			t.Fatal(name, Permissions(name))
		}
		target := Target{Provider: name, Profile: "account"}
		for _, requested := range []Permission{"", Default, WorkspaceWrite, AcceptEdits, Auto, Bypass, "invalid", "--permission-mode"} {
			if err := requested.Validate(name); (err == nil) != (requested == "" || slices.Contains(want, requested)) {
				t.Fatalf("%s %q: %v", name, requested, err)
			}
			v, err := SelectPermission(target, target, Bypass, requested, true)
			if requested != "" && !slices.Contains(want, requested) {
				if err == nil || v != "" || !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), fmt.Sprint(want)) || !strings.Contains(err.Error(), string(requested)) {
					t.Fatal(name, requested, v, err)
				}
				continue
			}
			effective := requested
			if requested == Default {
				effective = ""
			}
			if err != nil || v != effective || requested == "" && v.Name() != "default" || requested != "" && v.Name() != string(requested) {
				t.Fatal(name, v, err)
			}
		}
	}
}

//go:embed testdata/permissions.txt
var permissionsCases string

func TestPermissionInheritanceMatchesLean(t *testing.T) {
	lines := strings.Split(strings.TrimSpace(permissionsCases), "\n")
	if len(lines) != 48 {
		t.Fatalf("incomplete permissions truth table: got %d lines, want 48", len(lines))
	}
	for _, line := range lines {
		if rest, ok := strings.CutPrefix(line, "child "); ok {
			var autoDel, parentElevated, supported, readOnly, want bool
			if _, err := fmt.Sscan(rest, &autoDel, &parentElevated, &supported, &readOnly, &want); err != nil {
				t.Fatal(err)
			}
			parent := Default
			if parentElevated {
				parent = Bypass
			}
			childProvider := "codex"
			if !supported {
				childProvider = "unknown"
			}
			v := CapChildPermission(autoDel, parent, childProvider, readOnly)
			if want && v != parent || !want && v != "" {
				t.Fatalf("child %q: got %q want elevated=%v", line, v, want)
			}
			continue
		}
		var provider, profile, queued, supported, once, want bool
		if _, err := fmt.Sscan(line, &provider, &profile, &queued, &supported, &once, &want); err != nil {
			t.Fatal(err)
		}
		to := Target{Provider: "codex", Profile: "new"}
		if !supported {
			to.Provider = "unknown"
		}
		from := to
		if !provider {
			from.Provider = "claude"
		}
		if !profile {
			from.Profile = "old"
		}
		saved := Auto
		if once {
			saved = Bypass
		}
		v, err := SelectPermission(from, to, saved, "", queued)
		if err != nil || want && v != saved || !want && v != "" {
			t.Fatal(line, v, err)
		}
	}
}

func TestNoImplicitEscalationAcrossRequestsProperty(t *testing.T) {
	check := func(previous, next Target, choice uint8, queued bool) bool {
		saved := []Permission{"", Default, Auto, Bypass, "invalid", WorkspaceWrite, AcceptEdits}[choice%7]
		previous.Provider = "codex"
		if choice&8 == 0 {
			next.Provider = previous.Provider
		}
		if choice&16 == 0 {
			next.Profile = previous.Profile
		}
		v, err := SelectPermission(previous, next, saved, "", queued)
		keep := !queued && previous.Provider == next.Provider && previous.Profile == next.Profile && (saved == WorkspaceWrite || saved == Auto)
		if keep {
			return err == nil && v == saved
		}
		return err == nil && v == ""
	}
	testprop.Config{Cases: 1000}.Check(t, check)
	base := Target{Provider: "codex", Profile: "demo"}
	for _, saved := range []Permission{Auto, WorkspaceWrite, Default, Bypass, "", "invalid"} {
		if v, err := SelectPermission(base, base, saved, Default, false); v != "" || err != nil {
			t.Fatal(saved, v, err)
		}
		if v, err := SelectPermission(base, base, saved, "", false); err != nil || (saved == Default || saved == Bypass || saved == "invalid") && v != "" {
			t.Fatal(saved, v, err)
		}
	}
	at := Anchor{Target: base, Head: 1, Permission: Auto}
	old := Session{At: at, ID: "previous"}
	at.Permission = ""
	if Select(at, old, true) != Handoff {
		t.Fatal("authority changed but native state was reused")
	}
}
