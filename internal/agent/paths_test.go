package agent

import (
	_ "embed"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/testprop"
)

//go:embed testdata/ownership.txt
var ownershipCases string

func TestPathOwnershipMatchesLean(t *testing.T) {
	lines := strings.Split(strings.TrimSpace(ownershipCases), "\n")
	if len(lines) == 0 {
		t.Fatal("empty ownership truth table")
	}
	for _, line := range lines {
		var kind, a, b string
		var want bool
		if _, err := fmt.Sscan(line, &kind, &a, &b, &want); err != nil {
			t.Fatalf("parse %q: %v", line, err)
		}
		var got bool
		switch kind {
		case "covers":
			got = PathCovers(a, b)
		case "overlap":
			got = PathsOverlap(a, b)
		default:
			t.Fatalf("unknown kind %q", kind)
		}
		if got != want {
			t.Fatalf("%s(%q, %q) = %v, want %v", kind, a, b, got, want)
		}
	}
}

func TestPathOwnershipNormalizationAndScope(t *testing.T) {
	for _, bad := range []string{"", " ", ".", "..", "../a", "a/../../b", "/abs/path", "~/home", "C:/win", "a\x00b", "a\nb", strings.Repeat("a", MaxOwnedPathLen+1)} {
		if _, ok := NormalizeOwnedPath(bad); ok {
			t.Errorf("accepted invalid path %q", bad)
		}
	}
	for _, tc := range []struct{ in, want string }{
		{"internal/shell/", "internal/shell"},
		{"./internal/shell/shell.go", "internal/shell/shell.go"},
		{`internal\terminal\repl.go`, "internal/terminal/repl.go"},
		{"a/b/../c", "a/c"},
	} {
		got, ok := NormalizeOwnedPath(tc.in)
		if !ok || got != tc.want {
			t.Errorf("NormalizeOwnedPath(%q) = (%q, %v), want (%q, true)", tc.in, got, ok, tc.want)
		}
	}
	if _, ok := NormalizeOwnedPaths(nil); !ok {
		t.Fatal("empty list should be valid")
	}
	tooMany := make([]string, MaxOwnedPaths+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("f%d.go", i)
	}
	if _, ok := NormalizeOwnedPaths(tooMany); ok {
		t.Fatal("oversized path list accepted")
	}
	if _, ok := NormalizeOwnedPaths([]string{"ok.go", "../bad"}); ok {
		t.Fatal("invalid element accepted")
	}
	norm, ok := NormalizeOwnedPaths([]string{"internal/a/", "internal/a", "internal/b/x.go"})
	if !ok || !slices.Equal(norm, []string{"internal/a", "internal/b/x.go"}) {
		t.Fatalf("NormalizeOwnedPaths = (%v, %v)", norm, ok)
	}
	if PathCovers("", "a") || PathCovers("a", "") {
		t.Fatal("empty path should never cover")
	}
	if !PathSetsOverlap([]string{"internal/a"}, []string{"internal/a/sub.go"}) {
		t.Fatal("expected overlap")
	}
	if PathSetsOverlap([]string{"internal/a"}, []string{"internal/ab/sub.go"}) {
		t.Fatal("prefix without boundary must not overlap")
	}
	if got := OutOfScopePaths(nil, []string{"a.go"}); got != nil {
		t.Fatalf("unrestricted scope returned %v", got)
	}
	if got := OutOfScopePaths([]string{"internal/a"}, []string{"internal/a/x.go", "internal/b/y.go", "../escape"}); !slices.Equal(got, []string{"internal/b/y.go", "../escape"}) {
		t.Fatalf("OutOfScopePaths = %v", got)
	}
}

func TestPathsOverlapSymmetryAndReflexivityProperty(t *testing.T) {
	segments := []string{"a", "b", "ab", "c"}
	makePath := func(code uint8) string {
		n := int(code%3) + 1
		parts := make([]string, n)
		for i := range n {
			parts[i] = segments[(int(code>>uint(i*2)) % len(segments))]
		}
		return strings.Join(parts, "/")
	}
	testprop.Config{Cases: 500}.Check(t, func(x, y uint8) bool {
		a, b := makePath(x), makePath(y)
		return PathsOverlap(a, a) && PathsOverlap(a, b) == PathsOverlap(b, a)
	})
}
