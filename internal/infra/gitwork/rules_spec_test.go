package gitwork

import (
	_ "embed"
	"strings"
	"testing"
)

//go:embed testdata/prune.txt
var pruneCases string

func TestPruneMatchesLean(t *testing.T) {
	rows := strings.Split(strings.TrimSpace(pruneCases), "\n")
	if len(rows) != 8 {
		t.Fatal(rows)
	}
	for _, row := range rows {
		worktree, branch := pruneIdle(row[0] == '1', row[1] == '1', row[2] == '1')
		if worktree != (row[4] == '1') || branch != (row[5] == '1') {
			t.Error(row, worktree, branch)
		}
	}
}
