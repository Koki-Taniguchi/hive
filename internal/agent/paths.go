package agent

import (
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	MaxOwnedPaths   = 16
	MaxOwnedPathLen = 256
)

// NormalizeOwnedPath canonicalizes one workspace-relative ownership path
// (file or directory prefix). Absolute paths, parent traversal (".."),
// NUL/control characters, and empty strings are rejected.
func NormalizeOwnedPath(raw string) (string, bool) {
	if raw == "" || len(raw) > MaxOwnedPathLen || !utf8.ValidString(raw) {
		return "", false
	}
	if strings.ContainsFunc(raw, func(r rune) bool { return r == 0 || unicode.IsControl(r) }) {
		return "", false
	}
	s := strings.ReplaceAll(strings.TrimSpace(raw), `\`, `/`)
	if s == "" || strings.HasPrefix(s, "/") || strings.HasPrefix(s, "~") {
		return "", false
	}
	if len(s) >= 2 && s[1] == ':' {
		return "", false
	}
	cleaned := path.Clean(s)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", false
	}
	return cleaned, true
}

// NormalizeOwnedPaths validates, normalizes, and deduplicates a list of
// workspace-relative paths.
func NormalizeOwnedPaths(raw []string) ([]string, bool) {
	if len(raw) == 0 {
		return nil, true
	}
	if len(raw) > MaxOwnedPaths {
		return nil, false
	}
	out := make([]string, 0, len(raw))
	for _, p := range raw {
		norm, ok := NormalizeOwnedPath(p)
		if !ok {
			return nil, false
		}
		if !slices.Contains(out, norm) {
			out = append(out, norm)
		}
	}
	return out, true
}

// PathCovers reports whether owner covers target (exact match or directory
// prefix on a "/" boundary). Inputs must be normalized relative paths.
func PathCovers(owner, target string) bool {
	if owner == "" || target == "" {
		return false
	}
	return owner == target || strings.HasPrefix(target, owner+"/")
}

// PathsOverlap reports whether two normalized ownership paths conflict (either
// identical or one is an ancestor directory of the other).
func PathsOverlap(a, b string) bool {
	return PathCovers(a, b) || PathCovers(b, a)
}

// PathSetsOverlap reports whether any path in a overlaps with any path in b.
func PathSetsOverlap(a, b []string) bool {
	for _, x := range a {
		for _, y := range b {
			if PathsOverlap(x, y) {
				return true
			}
		}
	}
	return false
}

// OutOfScopePaths returns every changed file that is not covered by any path
// in owned. If owned is empty, no scope restriction applies.
func OutOfScopePaths(owned, changed []string) []string {
	if len(owned) == 0 || len(changed) == 0 {
		return nil
	}
	var out []string
	for _, f := range changed {
		norm, ok := NormalizeOwnedPath(f)
		if !ok {
			out = append(out, f)
			continue
		}
		covered := false
		for _, o := range owned {
			if PathCovers(o, norm) {
				covered = true
				break
			}
		}
		if !covered {
			out = append(out, norm)
		}
	}
	return out
}
