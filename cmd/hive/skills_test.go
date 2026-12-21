package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManageSkillsCLI(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	repo := filepath.Join(home, "repo")
	if err := os.MkdirAll(filepath.Join(repo, ".agents", "skills", "demo"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".agents", "skills", "demo", "SKILL.md"), []byte("---\nname: demo\ndescription: Demo skill\n---\nRun demo checks."), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "AGENTS.md"), []byte("# Repo Rules\nUse Go stdlib only."), 0o600); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	if err := manageSkills([]string{"list", "--project", repo}, &buf); err != nil {
		t.Fatalf("skills list failed: %v", err)
	}
	if !strings.Contains(buf.String(), "$demo") || !strings.Contains(buf.String(), "Demo skill") {
		t.Fatalf("unexpected list output:\n%s", buf.String())
	}

	buf.Reset()
	if err := manageSkills([]string{"show", "--project", repo, "demo"}, &buf); err != nil {
		t.Fatalf("skills show failed: %v", err)
	}
	if !strings.Contains(buf.String(), "Run demo checks.") {
		t.Fatalf("unexpected show output:\n%s", buf.String())
	}

	buf.Reset()
	if err := manageSkills([]string{"agents", "--project", repo, "--json"}, &buf); err != nil {
		t.Fatalf("skills agents failed: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(buf.Bytes(), &parsed); err != nil {
		t.Fatalf("invalid agents JSON: %v", err)
	}

	buf.Reset()
	if err := manageSkills([]string{"check", "--project", repo}, &buf); err != nil {
		t.Fatalf("skills check failed: %v", err)
	}
	if !strings.Contains(buf.String(), "1 valid skill(s), 1 AGENTS.md file(s), 0 issue(s)") {
		t.Fatalf("unexpected check output:\n%s", buf.String())
	}
}
