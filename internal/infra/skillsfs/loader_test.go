package skillsfs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/skills"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestDiscoverInstructionsHierarchyAndOverride(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	sub := filepath.Join(repo, "services", "api")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}

	writeFile(t, filepath.Join(home, ".agents", "AGENTS.md"), "User global rule.")
	writeFile(t, filepath.Join(repo, "AGENTS.md"), "Root repo rule.")
	writeFile(t, filepath.Join(sub, "AGENTS.md"), "Subdir base rule.")
	writeFile(t, filepath.Join(sub, "AGENTS.override.md"), "Subdir override rule.")

	getenv := func(k string) string {
		if k == "HOME" {
			return home
		}
		return ""
	}

	docs := DiscoverInstructions(sub, getenv)
	if len(docs) != 3 {
		t.Fatalf("got %d docs, want 3: %+v", len(docs), docs)
	}
	if docs[0].Scope != skills.ScopeUser || !strings.Contains(docs[0].Content, "User global") {
		t.Fatalf("docs[0] = %+v", docs[0])
	}
	if docs[1].Kind != "AGENTS.md" || !strings.Contains(docs[1].Content, "Root repo") {
		t.Fatalf("docs[1] = %+v", docs[1])
	}
	if docs[2].Kind != "AGENTS.override.md" || !strings.Contains(docs[2].Content, "Subdir override") {
		t.Fatalf("docs[2] = %+v", docs[2])
	}
}

func TestDiscoverSkillsPrecedenceAndValidation(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")

	writeFile(t, filepath.Join(home, ".agents", "skills", "shared", "SKILL.md"), "---\nname: shared\ndescription: user version\n---\nUser body")
	writeFile(t, filepath.Join(home, ".claude", "skills", "claude-only", "SKILL.md"), "---\nname: claude-only\ndescription: from claude\n---\nClaude body")
	writeFile(t, filepath.Join(repo, ".agents", "skills", "shared", "SKILL.md"), "---\nname: shared\ndescription: project version\n---\nProject body")
	writeFile(t, filepath.Join(repo, ".hive", "skills", "broken", "SKILL.md"), "no frontmatter here")

	getenv := func(k string) string {
		if k == "HOME" {
			return home
		}
		return ""
	}

	found, issues := DiscoverSkills(repo, getenv)
	if len(found) != 2 {
		t.Fatalf("got %d skills, want 2: %+v", len(found), found)
	}
	if found[0].Name != "shared" || found[0].Scope != skills.ScopeProject || found[0].Description != "project version" {
		t.Fatalf("project skill should override user skill: %+v", found[0])
	}
	if found[1].Name != "claude-only" || found[1].Scope != skills.ScopeUser {
		t.Fatalf("user fallback skill missing: %+v", found[1])
	}
	if len(issues) != 1 || !strings.Contains(issues[0].Message, "frontmatter") {
		t.Fatalf("expected 1 issue for broken SKILL.md, got %+v", issues)
	}

	loader := Loader{Getenv: getenv, Home: filepath.Join(home, "store")}
	if err := os.Mkdir(loader.Home, 0o700); err != nil {
		t.Fatal(err)
	}
	doc, avail := loader.LoadWorkspace(repo)
	if doc != "" || len(avail) != 2 {
		t.Fatalf("LoadWorkspace unexpected: doc=%q len=%d", doc, len(avail))
	}
	// A skill can be hidden everywhere and still be offered in one project.
	for _, c := range []struct {
		project, name string
		on            bool
		here, outside int
	}{
		{"", "claude-only", false, 1, 1},
		{repo, "claude-only", true, 2, 1},
		{repo, "shared", false, 1, 1},
		{"", "claude-only", true, 1, 2},
	} {
		if err := Choose(t.Context(), loader.Home, c.project, c.name, c.on); err != nil {
			t.Fatal(err)
		}
		_, here := loader.LoadWorkspace(repo)
		_, outside := loader.LoadWorkspace("")
		if len(here) != c.here || len(outside) != c.outside {
			t.Fatalf("%+v: got %+v and %+v", c, here, outside)
		}
	}
	if err := Choose(t.Context(), loader.Home, "", "Bad Name", true); err == nil {
		t.Fatal("accepted an invalid name")
	}
	writeFile(t, filepath.Join(loader.Home, choicesFile), "{")
	if _, avail := loader.LoadWorkspace(repo); avail != nil {
		t.Fatal("offered skills without knowing the choices", avail)
	}
	if err := Choose(t.Context(), loader.Home, "", "shared", true); err == nil {
		t.Fatal("replaced unreadable choices")
	}
}

func TestLinkedSkillsUseTheirRealLocation(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(home, "elsewhere", "linked")
	writeFile(t, filepath.Join(real, "SKILL.md"), "---\nname: linked\ndescription: d\n---\nBody")
	root := filepath.Join(home, ".hive", "skills")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"linked": real, "gone": filepath.Join(home, "missing")} {
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	found, _ := DiscoverSkills("", func(string) string { return home })
	if len(found) != 1 || found[0].Dir != real || found[0].Path != filepath.Join(real, "SKILL.md") {
		t.Fatalf("%+v", found)
	}
}
