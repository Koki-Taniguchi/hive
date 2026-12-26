package gitwork

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/domain"
)

// maxUntracked keeps stray data files out of a copy.
const maxUntracked = 32 << 20

// CopyBase returns the commit that a copy of dir starts from.
func (r Repository) CopyBase(ctx context.Context, dir string) (string, error) {
	if err := top(ctx, dir); err != nil {
		return "", err
	}
	if rel, err := filepath.Rel(dir, r.Home); err != nil || rel == "." || filepath.IsLocal(rel) {
		return "", errors.New("cannot copy a directory containing HIVE_HOME")
	}
	for _, path := range []string{dir, r.Home} {
		path, err := filepath.EvalSymlinks(path)
		if err != nil {
			return "", err
		}
		for _, temp := range r.Temp {
			if real, err := filepath.EvalSymlinks(temp); err == nil {
				temp = real
			}
			if rel, err := filepath.Rel(temp, path); err == nil && filepath.IsLocal(rel) {
				return "", errors.New("the sandbox of a copy could write to a directory for temporary files")
			}
		}
	}
	return head(ctx, dir, "HEAD")
}

// Copy creates the worktree of t at its base and brings over the current files
// of dir. Untracked files may hold secrets, so nothing is written to the Git
// object database. The index stays at the base: the copy shows every change of
// dir as unstaged or untracked.
func (r Repository) Copy(ctx context.Context, dir string, t domain.Thread) error {
	branch := t.Workspace.Branch
	if _, err := git(ctx, t.Project, "", "show-ref", "--verify", "--quiet", "refs/heads/"+branch); err == nil {
		return errors.New("the branch for the copy already exists")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Killing Git here would leave a half-made worktree that it cannot remove.
	always := context.WithoutCancel(ctx)
	if err := r.createWorktree(always, t); err != nil {
		// Git removes the worktree it could not finish, but not the branch.
		// Another process may have made a branch of that name with its own work.
		_, _ = git(always, t.Project, "", "update-ref", "-d", "refs/heads/"+branch, t.Workspace.Base)
		return err
	}
	if err := copyChanges(ctx, dir, t); err != nil {
		return errors.Join(err, r.Remove(always, t))
	}
	return nil
}

func copyChanges(ctx context.Context, dir string, t domain.Thread) error {
	diff := []string{"diff", "--name-only", "-z", "--no-renames", t.Workspace.Base, "--"}
	changed, err := git(ctx, dir, "", diff...)
	if err != nil {
		return err
	}
	// A file that left the index may still exist, but only as an untracked or
	// ignored one.
	kept, err := git(ctx, dir, "", slices.Insert(diff, 1, "--diff-filter=d")...)
	if err != nil {
		return err
	}
	others, err := git(ctx, dir, "", "ls-files", "-z", "--others", "--exclude-standard")
	if err != nil {
		return err
	}
	src, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenRoot(t.Dir())
	if err != nil {
		return err
	}
	defer dst.Close()
	// Remove all old paths first: a file may have become a directory. Go
	// backwards through the sorted paths: a directory that became a file must
	// lose its own files first.
	tracked := make(map[string]bool)
	for _, name := range slices.Backward(splitPaths(changed)) {
		if err := removeOld(src, dst, name); err != nil {
			return err
		}
	}
	names := splitPaths(kept)
	for _, name := range names {
		tracked[name] = true
	}
	for _, name := range slices.Concat(names, splitPaths(others)) {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := copyPath(src, dst, name, tracked[name]); err != nil {
			return err
		}
	}
	return nil
}

func splitPaths(raw string) []string {
	return strings.FieldsFunc(raw, func(r rune) bool { return r == 0 })
}

// lstat follows no symlink in the parents of name either. Git lists the old
// files of a directory that became a symlink, and those no longer exist.
func lstat(root *os.Root, name string) (fs.FileInfo, error) {
	for i := range len(name) {
		if name[i] != '/' {
			continue
		}
		if fi, err := root.Lstat(name[:i]); err != nil {
			return nil, err
		} else if !fi.IsDir() {
			return nil, fs.ErrNotExist
		}
	}
	return root.Lstat(name)
}

func removeOld(src, dst *os.Root, name string) error {
	old, err := lstat(dst, name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if old.IsDir() {
		// A submodule is an empty directory in the copy. Keep it, or it
		// would look deleted.
		if now, err := lstat(src, name); err == nil && now.IsDir() {
			return nil
		}
	}
	if err := dst.Remove(name); err != nil {
		return err
	}
	// Like Git, drop directories that became empty. A file may replace them.
	for dir := path.Dir(name); dir != "." && dst.Remove(dir) == nil; {
		dir = path.Dir(dir)
	}
	return nil
}

func copyPath(src, dst *os.Root, name string, tracked bool) error {
	fi, err := lstat(src, name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	switch {
	case fi.Mode().Type() == fs.ModeSymlink:
		target, err := src.Readlink(name)
		if err != nil {
			return err
		}
		if err := makeRoom(dst, name); err != nil {
			return err
		}
		return dst.Symlink(target, name)
	case !fi.Mode().IsRegular() || !tracked && fi.Size() > maxUntracked:
		return nil
	}
	in, err := src.Open(name)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) {
		return nil // deleted meanwhile, or not readable for a review anyway
	} else if err != nil {
		return err
	}
	defer in.Close()
	if err := makeRoom(dst, name); err != nil {
		return err
	}
	out, err := dst.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Chmod(fi.Mode().Perm()), out.Close())
}

// makeRoom also covers a path that is listed twice, such as a merge conflict
// or two spellings of one name on a case-insensitive disk.
func makeRoom(dst *os.Root, name string) error {
	if err := dst.MkdirAll(path.Dir(name), 0777); err != nil {
		return err
	}
	if err := dst.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// makeDeletable opens up read-only directories, such as a Go module cache. Git
// would stop at them and forget the worktree without deleting it.
func makeDeletable(dir string) {
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
		return
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return
	}
	defer root.Close()
	_ = fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = root.Chmod(name, 0700)
		}
		return nil
	})
}
