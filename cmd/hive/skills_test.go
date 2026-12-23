package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManageSkillsCLI(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("HIVE_HOME", filepath.Join(home, "store"))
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
	if err := manageSkills(t.Context(), []string{"list", "--project", repo}, &buf); err != nil {
		t.Fatalf("skills list failed: %v", err)
	}
	if !strings.Contains(buf.String(), "$demo") || !strings.Contains(buf.String(), "Demo skill") {
		t.Fatalf("unexpected list output:\n%s", buf.String())
	}

	buf.Reset()
	if err := manageSkills(t.Context(), []string{"show", "--project", repo, "demo"}, &buf); err != nil {
		t.Fatalf("skills show failed: %v", err)
	}
	if !strings.Contains(buf.String(), "Run demo checks.") {
		t.Fatalf("unexpected show output:\n%s", buf.String())
	}

	buf.Reset()
	if err := manageSkills(t.Context(), []string{"agents", "--project", repo, "--json"}, &buf); err != nil {
		t.Fatalf("skills agents failed: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(buf.Bytes(), &parsed); err != nil {
		t.Fatalf("invalid agents JSON: %v", err)
	}

	buf.Reset()
	if err := manageSkills(t.Context(), []string{"check", "--project", repo}, &buf); err != nil {
		t.Fatalf("skills check failed: %v", err)
	}
	if !strings.Contains(buf.String(), "1 valid skill(s), 1 AGENTS.md file(s), 0 issue(s)") {
		t.Fatalf("unexpected check output:\n%s", buf.String())
	}

	for _, step := range []struct {
		args []string
		off  bool
	}{
		{[]string{"disable", "demo", "--project", repo}, true},
		{[]string{"enable", "--project", repo, "$demo"}, false},
		{[]string{"disable", "demo", "--scope", "user", "--project", repo}, false},
	} {
		if err := manageSkills(t.Context(), step.args, io.Discard); err != nil {
			t.Fatal(step, err)
		}
		buf.Reset()
		if err := manageSkills(t.Context(), []string{"list", "--project", repo}, &buf); err != nil || strings.Contains(buf.String(), "(disabled)") != step.off {
			t.Fatal(step, err, buf.String())
		}
	}
	for _, bad := range [][]string{{"disable"}, {"disable", "missing", "--project", repo}, {"disable", "demo", "extra", "--project", repo}, {"enable", "demo", "--scope", "all", "--project", repo}} {
		if err := manageSkills(t.Context(), bad, io.Discard); err == nil {
			t.Fatal("accepted", bad)
		}
	}
}
