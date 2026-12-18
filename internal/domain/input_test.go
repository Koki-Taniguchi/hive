package domain

import (
	"strings"
	"testing"
)

func TestKeyAlphabetAndLength(t *testing.T) {
	for c := 0; c <= 255; c++ {
		want := strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-", rune(c))
		if ValidKey("k"+string(rune(c))) != want {
			t.Errorf("key character %d", c)
		}
	}
	for _, key := range []string{"A", "_", "0", "-", strings.Repeat("x", 128)} {
		if !ValidKey(key) {
			t.Fatal(key)
		}
	}
	for _, key := range []string{"", "../x", "語", "x\xff", strings.Repeat("a", 129)} {
		if ValidKey(key) {
			t.Fatal(key)
		}
	}
}

func TestPromptUsesUTF8Characters(t *testing.T) {
	full := strings.Repeat("🐝", 120_000)
	for _, text := range []string{"", " \n\t　", "a\xff", full + "a"} {
		if ValidatePrompt(text) == nil {
			t.Fatal(len(text))
		}
	}
	for _, text := range []string{"a", " x\n", full} {
		if err := ValidatePrompt(text); err != nil {
			t.Fatal(len(text), err)
		}
	}
}
