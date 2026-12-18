package gitwork

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/gitview"
)

// Capture uses an alternate index and a private tree ref. There is no commit
// on the user's branch and no mutation of the real staging area. New files
// are included only with explicit --checkpoints.
func (r Repository) Capture(ctx context.Context, t domain.Thread, run, phase string) (domain.Snapshot, error) {
	dir := t.Dir()
	var snap domain.Snapshot
	if phase != "before" && phase != "after" || run == "" {
		return snap, errors.New("invalid checkpoint identity")
	}
	if err := top(ctx, dir); err != nil {
		return snap, err
	}
	if rel, err := filepath.Rel(dir, r.Home); err != nil || rel == "." || filepath.IsLocal(rel) {
		return snap, errors.New("cannot snapshot a directory containing HIVE_HOME")
	}
	tmp, err := os.MkdirTemp(r.Home, "index-")
	if err != nil {
		return snap, err
	}
	defer os.RemoveAll(tmp)
	idx := filepath.Join(tmp, "index")
	snap.Head, err = head(ctx, dir, "HEAD")
	if err != nil {
		return domain.Snapshot{}, err
	}
	if _, err = git(ctx, dir, idx, "read-tree", snap.Head); err != nil {
		return domain.Snapshot{}, err
	}
	opt := "-u"
	if t.Workspace.Checkpoints {
		opt = "-A"
	}
	if _, err = git(ctx, dir, idx, "add", opt, "--", "."); err != nil {
		return domain.Snapshot{}, err
	}
	snap.Tree, err = git(ctx, dir, idx, "write-tree")
	if err != nil {
		return domain.Snapshot{}, err
	}
	if now, err := head(ctx, dir, "HEAD"); err != nil || now != snap.Head {
		return domain.Snapshot{}, errors.New("HEAD changed during checkpoint")
	}
	ref := fmt.Sprintf("refs/hive/checkpoints/%x/%s", sha256.Sum256([]byte(t.ID+"\x00"+run)), phase)
	if _, err = git(ctx, dir, idx, "update-ref", ref, snap.Tree, ""); err != nil {
		return domain.Snapshot{}, err
	}
	return snap, nil
}

type revisions struct{ dir string }

func (r revisions) Commit(ctx context.Context, ref string) (string, error) {
	return head(ctx, r.dir, ref)
}

func (r revisions) MergeBase(ctx context.Context, commit string) (string, error) {
	return git(ctx, r.dir, "", "merge-base", "HEAD", commit)
}

func (r Repository) Inspect(ctx context.Context, t domain.Thread, q domain.Inspection, turn domain.Turn) (string, error) {
	dir := t.Dir()
	if err := top(ctx, dir); err != nil {
		return "", err
	}
	args, err := gitview.Arguments(ctx, revisions{dir}, t, turn, q)
	if err != nil {
		return "", err
	}
	raw, err := git(ctx, dir, "", args...)
	if err != nil {
		return "", err
	}
	return gitview.Filter(raw, q.Search), nil
}
