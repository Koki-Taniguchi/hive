package gitwork

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain"
)

func TestRestoreUsesNewWorktree(t *testing.T) {
	r, src := fixture(t, "sha256")
	ctx := t.Context()
	src.Workspace.Checkpoints = true
	if err := r.Prepare(ctx, src, true); err != nil {
		t.Fatal(err)
	}
	write(t, src.Dir(), "file", "snapshot\n")
	write(t, src.Dir(), "created", "new\n")
	snap, err := r.Capture(ctx, src, "test", "after")
	if err != nil {
		t.Fatal(err)
	}
	write(t, src.Dir(), "file", "later\n")
	must(t, src.Dir(), "add", "file")
	dst := src
	dst.Workspace.Branch = "restore"
	dst.Workspace.Base = snap.Head
	dst.Workspace.Directory = filepath.Join(r.Home, "worktrees", "restored")
	for _, bad := range []domain.Snapshot{
		{}, {Head: snap.Head, Tree: strings.Repeat("z", 64)}, {Head: snap.Head, Tree: strings.Repeat("0", 64)}, {Head: strings.Repeat("z", 64), Tree: snap.Tree},
	} {
		tmp := dst
		tmp.Workspace.Base = bad.Head
		if err := r.Restore(ctx, tmp, bad); err == nil {
			t.Fatal("invalid snapshot", bad)
		}
		if _, err := os.Stat(dst.Dir()); !os.IsNotExist(err) {
			t.Fatal("touched destination before validation")
		}
	}
	if err := r.Restore(ctx, dst, snap); err != nil {
		t.Fatal(err)
	}
	if err := r.Restore(ctx, dst, snap); err == nil {
		t.Fatal("replaced an existing checkout")
	}
	for path, want := range map[string]string{filepath.Join(src.Dir(), "file"): "later\n", filepath.Join(dst.Dir(), "file"): "snapshot\n", filepath.Join(dst.Dir(), "created"): "new\n"} {
		if got, err := os.ReadFile(path); err != nil || string(got) != want {
			t.Fatal(path, string(got), err)
		}
	}
	if must(t, dst.Dir(), "diff", "--cached") != "" || must(t, src.Dir(), "show", ":file") != "later" || must(t, dst.Dir(), "rev-parse", "HEAD") != snap.Head {
		t.Fatal("unexpected staged or committed files")
	}
}
