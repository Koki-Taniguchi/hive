package gitwork

import (
	"path/filepath"
	"testing"
)

func TestComparisonCommit(t *testing.T) {
	for _, format := range []string{"sha1", "sha256"} {
		repo, thread := fixture(t, format)
		commitHash, err := repo.Commit(t.Context(), thread.Project, "main")
		if err != nil || commitHash != must(t, thread.Project, "rev-parse", "HEAD") {
			t.Fatal(commitHash, err)
		}
		write(t, thread.Project, "file", "other")
		must(t, thread.Project, "add", "file")
		commit(t, thread.Project, "second")
		if v, err := repo.Commit(t.Context(), thread.Project, commitHash); err != nil || v != commitHash {
			t.Fatal(v, err)
		}
		for _, bad := range []string{"", "--help", "missing"} {
			if _, err := repo.Commit(t.Context(), thread.Project, bad); err == nil {
				t.Fatal(bad)
			}
		}
		if _, err := repo.Commit(t.Context(), filepath.Join(thread.Project, "file"), "HEAD"); err == nil {
			t.Fatal("invalid project")
		}
	}
}
