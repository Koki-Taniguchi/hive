package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestForkAndRewindCommands(t *testing.T) {
	w := setup(t)
	project := gitProject(t, w)
	invoke(t, 0, "thread", "start", "--worktree", "--request-id", "root", project, "origin-text")
	root := filepath.Join(w.dir, "store", "worktrees", "root")
	tracked := filepath.Join(root, "tracked")
	if err := os.WriteFile(tracked, []byte("updated\n"), 0600); err != nil {
		t.Fatal(err)
	}
	invoke(t, 0, "thread", "send", "--request-id", "next", "root", "later-text")
	invoke(t, 0, "thread", "fork", "--at", "root", "--worktree", "--request-id", "fork", "root", "branched-text")
	invoke(t, 0, "thread", "rewind", "--files", "root", "root")
	if v, err := os.ReadFile(tracked); err != nil || string(v) != "updated\n" {
		t.Fatal(string(v), err)
	}
	if v, err := os.ReadFile(filepath.Join(root+"-rewind-2", "tracked")); err != nil || string(v) != "before\n" {
		t.Fatal(string(v), err)
	}
	if got := invoke(t, 0, "thread", "context", "--json", "root"); !strings.Contains(got, "origin-text") || strings.Contains(got, "later-text") {
		t.Fatal(got)
	}
	if got := invoke(t, 0, "thread", "show", "root"); !strings.Contains(got, "later-text") {
		t.Fatal(got)
	}
	if got := invoke(t, 1, "thread", "rewind", "root", "unknown"); got != "hive: turn not found\n" {
		t.Fatal(got)
	}
	invoke(t, 0, "thread", "clear", "root")
	if got := invoke(t, 0, "thread", "context", "fork"); !strings.Contains(got, "origin-text") || !strings.Contains(got, "branched-text") || strings.Contains(got, "later-text") {
		t.Fatal(got)
	}
}
