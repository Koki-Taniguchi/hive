package mcpconfig

import (
	"strings"
	"testing"
)

func TestEnvironmentReferenceSyntaxBeforeLookup(t *testing.T) {
	for _, ref := range []string{"NAME}", "${NAME", "abNAME}", "${NAME!", "${}", "${1x}", "${a:b}", "${A:-$B}", "${A:-bad}}"} {
		got, err := expand(ref, func(string) (string, bool) { t.Fatalf("looked up %q", ref); return "", false })
		if got != "" || err == nil {
			t.Error(ref, got, err)
		}
	}
}

func TestInvalidReferenceDoesNotReadEarlierValues(t *testing.T) {
	s := Server{Command: "tool", Env: map[string]string{"A": "${FIRST}", "B": "literal"}}
	if err := s.Validate(); err == nil {
		t.Fatal("accepted invalid second value")
	}
	_, err := s.Resolve(func(string) (string, bool) { t.Fatal("read before completing validation"); return "", false })
	if err == nil {
		t.Fatal("expected validation failure")
	}
}

func TestExpansionFallbackUsesPresenceAndContent(t *testing.T) {
	for _, tc := range []struct {
		value   string
		present bool
		want    string
	}{
		{"", true, "default"}, {"ignored", false, "default"}, {"ok", true, "ok"},
	} {
		lookup := func(name string) (string, bool) {
			if name != "_A0" {
				t.Fatal(name)
			}
			return tc.value, tc.present
		}
		got, err := expand("${env:_A0:-default}", lookup)
		if err != nil || got != tc.want {
			t.Error(tc, got, err)
		}
		if tc.want == "default" {
			if v, err := expand("${_A0}", lookup); err == nil || v != "" {
				t.Error(tc, v, err)
			}
		}
	}
}

func TestExpandedValueByteLimits(t *testing.T) {
	for _, n := range []int{65536, 65537} {
		v := strings.Repeat("v", n)
		got, err := expand("${VAR}", func(string) (string, bool) { return v, true })
		if n == 65536 && (err != nil || got != v) || n > 65536 && (err == nil || got != "") {
			t.Error(n, len(got), err)
		}
	}
}

func TestPublicOAuthClientDoesNotResolveSecrets(t *testing.T) {
	v := Server{URL: "https://example.invalid", OAuth: &OAuth{}}
	got, err := v.Resolve(func(string) (string, bool) { t.Fatal("unexpected lookup"); return "", false })
	if err != nil || got.ClientSecret != "" || got.Bearer != "" {
		t.Fatal(err)
	}
}
