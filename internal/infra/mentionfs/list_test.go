package mentionfs

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestListAndMatchFiles(t *testing.T) {
	if got := ListFiles("relative"); got != nil {
		t.Fatalf("expected nil for relative path, got %v", got)
	}
	if got := ListFiles(filepath.Join(t.TempDir(), "missing")); got != nil {
		t.Fatalf("expected nil for missing dir, got %v", got)
	}

	dir := t.TempDir()
	for _, rel := range []string{
		"README.md",
		"cmd/hive/main.go",
		"internal/terminal/popup.go",
		".git/config",
		"node_modules/pkg/index.js",
	} {
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("README.md", filepath.Join(dir, "link.md")); err != nil {
		t.Fatal(err)
	}

	files := ListFiles(dir)
	want := []string{"README.md", "cmd/hive/main.go", "internal/terminal/popup.go"}
	if !slices.Equal(files, want) {
		t.Fatalf("got %v want %v", files, want)
	}

	matched := MatchFiles(files, "main", 5)
	if !slices.Equal(matched, []string{"cmd/hive/main.go"}) {
		t.Fatalf("matched = %v", matched)
	}
	limited := MatchFiles(files, "", 2)
	if len(limited) != 2 {
		t.Fatalf("limited = %v", limited)
	}
}
