package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManagePolicyCLI(t *testing.T) {
	home := t.TempDir()
	var out bytes.Buffer

	if err := managePolicy(home, []string{"templates", "strict"}, &out); err != nil {
		t.Fatalf("templates strict: %v", err)
	}
	policyPath := filepath.Join(home, "managed-policy.json")
	if err := os.WriteFile(policyPath, out.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}

	out.Reset()
	if err := managePolicy(home, []string{"check", policyPath}, &out); err != nil || !strings.Contains(out.String(), "Policy OK") {
		t.Fatalf("check file: %q err=%v", out.String(), err)
	}
	out.Reset()
	if err := managePolicy(home, []string{"show"}, &out); err != nil || !strings.Contains(out.String(), "acceptEdits") {
		t.Fatalf("show: %q err=%v", out.String(), err)
	}
	out.Reset()
	if err := managePolicy(home, []string{"settings"}, &out); err != nil || !strings.Contains(out.String(), "(locked)") {
		t.Fatalf("settings: %q err=%v", out.String(), err)
	}
}
