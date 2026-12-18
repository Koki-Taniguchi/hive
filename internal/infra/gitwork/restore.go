package gitwork

import (
	"context"
	"encoding/hex"
	"errors"

	"github.com/Koki-Taniguchi/hive/internal/domain"
)

// Restore is only for a fresh worktree. A two-tree read refuses conflicting
// local changes. Leave the restored files unstaged relative to the old HEAD.
func (r Repository) Restore(ctx context.Context, dst domain.Thread, snap domain.Snapshot) error {
	if dst.Workspace.Branch == "" || dst.Workspace.Base != snap.Head || len(snap.Tree) != len(snap.Head) || (len(snap.Tree) != 40 && len(snap.Tree) != 64) {
		return errors.New("invalid checkpoint")
	}
	if _, err := hex.DecodeString(snap.Tree); err != nil {
		return err
	}
	if _, err := hex.DecodeString(snap.Head); err != nil {
		return err
	}
	if _, err := git(ctx, dst.Project, "", "cat-file", "-e", snap.Tree+"^{tree}"); err != nil {
		return err
	}
	if err := r.Prepare(ctx, dst, true); err != nil {
		return err
	}
	if _, err := git(ctx, dst.Dir(), "", "read-tree", "-m", "-u", snap.Head, snap.Tree); err != nil {
		return err
	}
	_, err := git(ctx, dst.Dir(), "", "read-tree", snap.Head)
	return err
}
