package policy

import "testing"

func TestCanonicalProviderPreservesScopeAndUnknownNames(t *testing.T) {
	for in, want := range map[string]string{"": "", "codex": "codex", "pi": "pi", "claude": "claude", "antigravity": "agy", "agy": "agy", "other": "other", "Antigravity": "Antigravity"} {
		if got := CanonicalProvider(in); got != want || CanonicalProvider(got) != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
}
