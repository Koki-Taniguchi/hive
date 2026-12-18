package terminal

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestImportSelectorsAndProjectAreIndependent(t *testing.T) {
	for _, selector := range []string{"--list", "--recent", "--file selected.jsonl"} {
		v, err := ParseImport(fixtureProjects{}, strings.Fields("--provider codex --project /link "+selector))
		if err != nil || v.Provider != "codex" || v.Project != testProject || v.List != (selector == "--list") || v.Recent != (selector == "--recent") || (v.File == "selected.jsonl") != strings.HasPrefix(selector, "--file") || v.Fork || v.JSON || len(v.IDs) > 0 {
			t.Fatal(selector, v, err)
		}
	}
	fixed := []string{"--provider", "pi"}
	ids := make([]string, 101)
	for i := range ids {
		ids[i] = fmt.Sprint(i + 1)
	}
	for _, n := range []int{1, 99, 100, 101} {
		v, err := ParseImport(fixtureProjects{}, append(fixed, ids[:n]...))
		if (err == nil) != (n <= 100) || err == nil && (!slices.Equal(v.IDs, ids[:n]) || v.List || v.Recent || v.JSON) {
			t.Fatal(n, err)
		}
	}
	if _, err := ParseImport(fixtureProjects{}, append(fixed, "")); err == nil {
		t.Fatal("empty ID")
	}
}

func TestImportSelectionRequiresOneProvider(t *testing.T) {
	for _, bad := range []string{"", "--file x", "--provider", "--provider pi --list --file x", "--provider claude --list a", "--provider pi --recent a", "--provider pi x x", "--provider pi --fork-session", "--provider pi --unsupported", "--provider pi --project nonexisting", "--provider pi " + strings.Repeat("x ", 101)} {
		if _, err := ParseImport(fixtureProjects{}, strings.Fields(bad)); err == nil {
			t.Fatal(bad)
		}
	}
	v, err := ParseImport(fixtureProjects{}, []string{"--provider", "pi", "--json"})
	if err != nil || v.Project == "" || !v.List || !v.JSON || v.Provider != "pi" {
		t.Fatal(v, err)
	}
	v, err = ParseImport(fixtureProjects{}, []string{"--provider", "codex", "--fork-session", "a", "b"})
	if err != nil || v.List || v.Recent || !v.Fork || len(v.IDs) != 2 || v.IDs[1] != "b" {
		t.Fatal(v, err)
	}
}
