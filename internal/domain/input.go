package domain

import (
	"errors"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// ValidProject checks the spelling of a project key, not its existence.
// The CLI resolves symlinks before passing a path to the service.
func ValidProject(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path && utf8.ValidString(path) && !strings.ContainsRune(path, '\x00')
}

// ValidKey describes hive's own thread, request, and steering identifiers.
// Provider-assigned identifiers follow each provider's rules.
func ValidKey(s string) bool {
	if len(s) == 0 || len(s) > 128 {
		return false
	}
	for _, c := range s {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

// ValidatePrompt applies the same character limit to regular messages,
// delegated tasks, and additional instructions.
func ValidatePrompt(text string) error {
	if strings.TrimSpace(text) == "" || !utf8.ValidString(text) || utf8.RuneCountInString(text) > 120_000 {
		return errors.New("expected 1 to 120000 characters of UTF-8 text")
	}
	return nil
}
