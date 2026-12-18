package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/infra/journal"
	"github.com/Koki-Taniguchi/hive/internal/terminal"
)

func TestInteractiveDiffUsesResumedCheckout(t *testing.T) {
	w := setup(t)
	project := gitProject(t, w)
	t.Setenv("HIVE_NO_SERVER", "1")
	t.Chdir(project)
	invoke(t, 0, "thread", "start", "--worktree", "--request-id", "review", "--base", "main", "ask")
	store := filepath.Join(w.dir, "store")
	for dir, text := range map[string]string{
		project: "selected parent\n",
		filepath.Join(store, "worktrees", "review"): "selected child\nanother line\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, "tracked"), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	db, err := journal.Open(store)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	app := localService(db, store, filepath.Join(w.bin, "hive"))
	var out, logs strings.Builder
	ui := terminal.Client{
		Interactive: true, Projects: localProjects{}, API: host.New(host.Bind(app)),
		In:  strings.NewReader("/diff --source base --revision main --path tracked --search \"selected child\"\n/exit\n"),
		Out: &out, Err: &logs,
	}
	if code := ui.Run(t.Context(), []string{"--resume", "review"}); code != 0 || !strings.Contains(out.String(), "+selected child") ||
		strings.Contains(out.String(), "selected parent") || strings.Contains(out.String(), "another line") || strings.Contains(out.String(), "-before") {
		t.Fatal(code, out.String(), logs.String())
	}
}
