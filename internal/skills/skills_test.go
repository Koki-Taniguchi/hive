//go:build hiveunit

package skills

import (
	"strings"
	"testing"
)

func TestValidNameAndParseSkillMD(t *testing.T) {
	for _, ok := range []string{"rex", "yab-browser", "my-skill-2", "a"} {
		if !ValidName(ok) {
			t.Errorf("expected valid name %q", ok)
		}
	}
	for _, bad := range []string{"", "Upper", "has_underscore", "-leading", "trailing-", "double--dash", strings.Repeat("a", 65)} {
		if ValidName(bad) {
			t.Errorf("expected invalid name %q", bad)
		}
	}

	raw := `---
name: yab-browser
description: >
  Control the local browser
  for web workflows.
license: MIT
compatibility: macOS
---
# Yab Browser

Use this skill for web navigation.
`
	sk, err := ParseSkillMD(raw, Skill{Scope: ScopeUser, Source: "~/.agents/skills", Path: "/home/.agents/skills/yab-browser/SKILL.md"})
	if err != nil {
		t.Fatalf("ParseSkillMD failed: %v", err)
	}
	if sk.Name != "yab-browser" || sk.Description != "Control the local browser for web workflows." || sk.License != "MIT" || sk.Compatibility != "macOS" {
		t.Fatalf("unexpected skill metadata: %+v", sk)
	}
	if !strings.Contains(sk.Body, "Use this skill for web navigation.") {
		t.Fatalf("unexpected skill body: %q", sk.Body)
	}

	// Literal block scalar (|) and quoted fields and fallback name from meta.
	raw2 := "---\ndescription: |\n  Line one\n  Line two\nlicense: \"BSD-3-Clause\"\n---"
	sk2, err := ParseSkillMD(raw2, Skill{Name: "from-dir"})
	if err != nil || sk2.Name != "from-dir" || sk2.License != "BSD-3-Clause" {
		t.Fatalf("fallback parse failed: %+v err=%v", sk2, err)
	}

	// Error cases.
	for _, bad := range []string{
		"\xff\xfe",
		"no frontmatter",
		"---\nunclosed: true\nbody",
		"---\nname: BadName\ndescription: x\n---\nbody",
		"---\nname: ok-name\n---\nmissing description",
	} {
		if _, err := ParseSkillMD(bad, Skill{}); err == nil {
			t.Errorf("expected error for %q", bad)
		}
	}
}

func TestExtractAndResolveMentionsAndRendering(t *testing.T) {
	prompt := "Use $rex and $yab-browser (also $rex), ignore $HOME $PATH $fooBar $foo_bar ${var} $1."
	got := ExtractMentions(prompt)
	if len(got) != 2 || got[0] != "rex" || got[1] != "yab-browser" {
		t.Fatalf("ExtractMentions = %v", got)
	}

	avail := []Skill{
		{Name: "rex", Description: "Control <rex> panes & tabs", Scope: ScopeUser, Path: "/home/.agents/skills/rex/SKILL.md", Body: "Run rex commands."},
		{Name: "imozuru", Description: "Literature dive", Scope: ScopeProject, Path: "/repo/.agents/skills/imozuru/SKILL.md", Body: "Dig into papers."},
	}
	act := ResolveMentions(prompt, avail)
	if len(act) != 1 || act[0].Name != "rex" {
		t.Fatalf("ResolveMentions = %+v", act)
	}
	if ResolveMentions("plain prompt", avail) != nil {
		t.Fatal("expected nil for plain prompt")
	}

	cat := RenderCatalog(avail)
	if !strings.Contains(cat, "<available_skills>") || !strings.Contains(cat, "&lt;rex&gt;") {
		t.Fatalf("unexpected catalog:\n%s", cat)
	}
	long := RenderCatalog([]Skill{
		{Name: "words", Description: strings.Repeat("word ", 100)},
		{Name: "kana", Description: strings.Repeat("あ", 500)},
	})
	if !strings.Contains(long, ">"+strings.Repeat("word ", 31)+"word…<") || !strings.Contains(long, ">"+strings.Repeat("あ", catalogRunes)+"…<") {
		t.Fatalf("long descriptions were not shortened:\n%s", long)
	}
	if got := RenderCatalog([]Skill{{Name: "x", Description: "a\x1b[2J\u202eb"}}); !strings.Contains(got, ">a [2J b<") {
		t.Fatalf("control characters in the catalog: %q", got)
	}
	if RenderCatalog(nil) != "" {
		t.Fatal("expected empty catalog for nil skills")
	}

	rendered := RenderActivated(avail)
	if !strings.Contains(rendered, `<activated_skill name="rex"`) || !strings.Contains(rendered, "Dig into papers.") {
		t.Fatalf("unexpected activated rendering:\n%s", rendered)
	}
	if RenderActivated(nil) != "" {
		t.Fatal("expected empty activated rendering for nil")
	}
}

func TestMergeInstructions(t *testing.T) {
	if MergeInstructions(nil, 0) != "" {
		t.Fatal("expected empty merge")
	}
	docs := []InstructionDoc{
		{Path: "/home/.agents/AGENTS.md", Scope: ScopeUser, Kind: "AGENTS.md", Content: "Global rule."},
		{Path: "/repo/AGENTS.md", Scope: ScopeProject, Kind: "AGENTS.md", Content: "   "},
		{Path: "/repo/AGENTS.override.md", Scope: ScopeProject, Kind: "AGENTS.override.md", Content: "Repo override rule."},
	}
	merged := MergeInstructions(docs, 0)
	if !strings.Contains(merged, "Global rule.") || !strings.Contains(merged, "Repo override rule.") {
		t.Fatalf("unexpected merged instructions:\n%s", merged)
	}
	// Tight budget truncates cleanly on UTF-8 boundary.
	longDocs := []InstructionDoc{
		{Path: "/a/AGENTS.md", Scope: ScopeProject, Kind: "AGENTS.md", Content: strings.Repeat("あ", 200)},
	}
	truncated := MergeInstructions(longDocs, 120)
	if len(truncated) > 120 || len(truncated) == 0 {
		t.Fatalf("unexpected truncated length %d", len(truncated))
	}
}
