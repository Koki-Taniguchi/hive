package webhook

import (
	"strings"
	"testing"
)

func TestSignatureMatchesGitHub(t *testing.T) {
	// Example from GitHub's "Validating webhook deliveries" documentation.
	const want = "sha256=757107ea0eb2509fc211221cce984b8a37570b6d7586c22c46f4379c8b043e17"
	body := []byte("Hello, World!")
	if got := Sign("It's a Secret to Everybody", body); got != want {
		t.Fatal(got)
	}
	for _, header := range []string{want, strings.TrimPrefix(want, SignaturePrefix), " " + strings.ToUpper(want[7:]) + "\n"} {
		if !VerifySignature("It's a Secret to Everybody", body, header) {
			t.Error(header)
		}
	}
}

func TestSignatureRejects(t *testing.T) {
	body := []byte(`{"a":1}`)
	good := Sign("s", body)
	for name, c := range map[string]struct {
		secret, header string
		body           []byte
	}{
		"empty secret":   {"", Sign("", body), body},
		"other secret":   {"t", good, body},
		"other body":     {"s", good, []byte(`{"a":2}`)},
		"truncated":      {"s", good[:len(good)-2], body},
		"not hex":        {"s", "sha256=zz", body},
		"empty header":   {"s", "", body},
		"other prefix":   {"s", "sha1=" + good[7:], body},
		"double prefix":  {"s", "sha256=" + good, body},
		"trailing bytes": {"s", good + "00", body},
		"trailing junk":  {"s", good + "z", body},
		"odd length":     {"s", good + "0", body},
	} {
		if VerifySignature(c.secret, c.body, c.header) {
			t.Error(name)
		}
	}
}
