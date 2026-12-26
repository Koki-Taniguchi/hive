// Package gitwork operates on explicit project roots without changing the
// caller's cwd, branch, index or Git environment.
package gitwork

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/infra/private"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

type Repository struct {
	Home string
	// Temp lists the directories that a sandboxed CLI may write to besides its
	// workspace.
	Temp []string
}

// Keep output bounded even for a diff against a huge repository.
type bounded struct {
	buffer bytes.Buffer
	max    int
}

func (b *bounded) Write(p []byte) (int, error) {
	if len(p) > b.max-b.buffer.Len() {
		return 0, errors.New("git response too large; narrow the path")
	}
	return b.buffer.Write(p)
}

func git(ctx context.Context, dir, index string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"--no-pager", "--literal-pathspecs", "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "color.ui=never"}, args...)...)
	cmd.Dir = dir
	for _, pair := range os.Environ() {
		if !strings.HasPrefix(pair, "GIT_") && !strings.HasPrefix(pair, "HIVE_") {
			cmd.Env = append(cmd.Env, pair)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0", "GIT_NO_LAZY_FETCH=1", "LC_ALL=C")
	if index != "" {
		cmd.Env = append(cmd.Env, "GIT_INDEX_FILE="+index)
	}
	cmd.WaitDelay = 2 * time.Second
	out := bounded{max: 4 << 20}
	log := bounded{max: 8192}
	cmd.Stdout = &out
	cmd.Stderr = &log
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		text := ""
		if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.ExitCode() == 1 {
			text = out.buffer.String() // merge-tree lists the conflicts this way
		}
		return text, fmt.Errorf("git %s: %w %s", args[0], err, strings.TrimSpace(log.buffer.String()))
	}
	return strings.TrimSuffix(out.buffer.String(), "\n"), nil
}

func head(ctx context.Context, dir, ref string) (string, error) {
	if ref == "" || strings.HasPrefix(ref, "-") || strings.ContainsAny(ref, "\n\r\x00") {
		return "", errors.New("invalid Git revision")
	}
	return git(ctx, dir, "", "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
}

func top(ctx context.Context, dir string) error {
	root, err := git(ctx, dir, "", "rev-parse", "--show-toplevel")
	if err != nil {
		return err
	}
	if filepath.Clean(root) != filepath.Clean(dir) {
		return errors.New("choose the repository root for Git operations")
	}
	return nil
}

// CurrentBranch returns the active Git branch name (or short commit SHA on a
// detached HEAD) for dir, or "" when dir is not inside a Git repository.
func CurrentBranch(ctx context.Context, dir string) string {
	if dir == "" {
		return ""
	}
	if branch, err := git(ctx, dir, "", "symbolic-ref", "--short", "HEAD"); err == nil && branch != "" {
		return branch
	}
	if sha, err := git(ctx, dir, "", "rev-parse", "--short", "HEAD"); err == nil && sha != "" {
		return sha
	}
	return ""
}

// Resolve a comparison's starting snapshot once, before creating any
// worktrees. A branch may advance while the individual CLIs are starting.
func (r Repository) Commit(ctx context.Context, project, ref string) (string, error) {
	if err := top(ctx, project); err != nil {
		return "", err
	}
	return head(ctx, project, ref)
}

func (r Repository) Prepare(ctx context.Context, t domain.Thread, create bool) error {
	ws := t.Workspace
	if create && ws.Scratch {
		return createScratch(r.Home, t.Dir())
	}
	if ws.Branch != "" {
		if err := top(ctx, t.Project); err != nil {
			return err
		}
		if create {
			if err := r.createWorktree(ctx, t); err != nil {
				return err
			}
		}
		if err := top(ctx, t.Dir()); err != nil {
			return err
		}
		parent, err := git(ctx, t.Project, "", "rev-parse", "--path-format=absolute", "--git-common-dir")
		if err != nil {
			return err
		}
		common, err := git(ctx, t.Dir(), "", "rev-parse", "--path-format=absolute", "--git-common-dir")
		if err != nil {
			return err
		}
		branch, err := git(ctx, t.Dir(), "", "symbolic-ref", "--short", "HEAD")
		if err != nil || common != parent || branch != ws.Branch {
			return errors.New("managed worktree repository or branch changed; inspect before resuming")
		}
	}
	fi, err := os.Stat(t.Dir())
	if err != nil || !fi.IsDir() {
		return errors.New("working directory unavailable; restore it or move the idle thread")
	}
	return nil
}

func createScratch(home, path string) error {
	if err := privateParent(home, "scratch", path); err != nil {
		return err
	}
	return os.Mkdir(path, 0700)
}

func privateParent(home, kind, path string) error {
	parent := filepath.Join(home, kind)
	if !filepath.IsAbs(home) || filepath.Clean(path) != path || filepath.Dir(path) != parent {
		return errors.New("invalid managed directory")
	}
	if err := os.Mkdir(parent, 0700); err != nil && !os.IsExist(err) {
		return err
	}
	fi, err := os.Lstat(parent)
	if err != nil || !fi.IsDir() || fi.Mode().Perm()&0077 != 0 {
		return errors.New("managed parent must be private")
	}
	if _, err = os.Lstat(path); !os.IsNotExist(err) {
		return errors.New("managed directory already exists or cannot be inspected")
	}
	return nil
}

func (r Repository) createWorktree(ctx context.Context, t domain.Thread) error {
	if err := privateParent(r.Home, "worktrees", t.Dir()); err != nil {
		return err
	}
	ws := t.Workspace
	if _, err := git(ctx, t.Project, "", "check-ref-format", "refs/heads/"+ws.Branch); err != nil {
		return err
	}
	commit, err := head(ctx, t.Project, ws.Base)
	if err != nil {
		return err
	}
	common, err := git(ctx, t.Project, "", "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	// Git fails if it reads another worktree of the same repository while that
	// one is still being added. Other hive processes may be adding one too.
	name := fmt.Sprintf("worktree-%x", sha256.Sum256([]byte(common)))
	return private.Store{Dir: r.Home}.Locked(ctx, name, func(private.Document) error {
		_, err := git(ctx, t.Project, "", "worktree", "add", "-b", ws.Branch, "--", t.Dir(), commit)
		return err
	})
}

// Remove deletes a managed child Git worktree directory and its hive/ branch
// under the repository's worktree lock. Only paths directly under
// <Home>/worktrees/ are accepted.
func (r Repository) Remove(ctx context.Context, t domain.Thread) error {
	ws := t.Workspace
	if ws.Branch == "" || ws.Directory == "" {
		return nil
	}
	parent := filepath.Join(r.Home, "worktrees")
	clean := filepath.Clean(ws.Directory)
	if !filepath.IsAbs(r.Home) || clean != ws.Directory || filepath.Dir(clean) != parent {
		return errors.New("invalid managed worktree path")
	}
	if err := top(ctx, t.Project); err != nil {
		return err
	}
	common, err := git(ctx, t.Project, "", "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	name := fmt.Sprintf("worktree-%x", sha256.Sum256([]byte(common)))
	return private.Store{Dir: r.Home}.Locked(ctx, name, func(private.Document) error {
		if _, err := os.Lstat(clean); err == nil {
			makeDeletable(clean)
			if _, err := git(ctx, t.Project, "", "worktree", "remove", "--force", "--", clean); err != nil {
				return err
			}
		}
		_, _ = git(ctx, t.Project, "", "worktree", "prune")
		if strings.HasPrefix(ws.Branch, "hive/") {
			_, _ = git(ctx, t.Project, "", "branch", "-D", "--", ws.Branch)
		}
		return nil
	})
}

// Untouched looks at the real index, too, and at ignored files.
func (r Repository) Untouched(ctx context.Context, t domain.Thread) (bool, error) {
	if err := top(ctx, t.Dir()); err != nil {
		return false, err
	}
	out, err := git(ctx, t.Dir(), "", "status", "--porcelain", "--untracked-files=all", "--ignored")
	return out == "", err
}

// Pruned counts the outcome of a cleanup.
type Pruned struct {
	Removed  int
	Unmerged []string // branches kept because only they hold some commits
}

// pruneIdle decides what to delete for a child that is not running. Commits
// that no other branch or tag has are never deleted, not even by force.
func pruneIdle(clean, merged, force bool) (worktree, branch bool) {
	worktree = force || clean && merged
	return worktree, worktree && merged
}

// PruneChildWorktrees removes stale hive/child-* worktrees under
// <Home>/worktrees that are no longer active. Worktrees with uncommitted
// changes or unmerged commits stay unless force is true. The changes in a
// disposable copy are not its own, so they do not count.
func (r Repository) PruneChildWorktrees(ctx context.Context, force bool, active map[string]bool) (Pruned, error) {
	var out Pruned
	root := filepath.Join(r.Home, "worktrees")
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return out, err
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, "child-") || active[name] {
			continue
		}
		wtDir := filepath.Join(root, name)
		branch, err := git(ctx, wtDir, "", "symbolic-ref", "--short", "HEAD")
		if err != nil || !strings.HasPrefix(branch, "hive/child-") {
			continue
		}
		common, err := git(ctx, wtDir, "", "rev-parse", "--path-format=absolute", "--git-common-dir")
		if err != nil {
			continue
		}
		project := filepath.Dir(common)
		lockName := fmt.Sprintf("worktree-%x", sha256.Sum256([]byte(common)))
		if err := (private.Store{Dir: r.Home}).Locked(ctx, lockName, func(private.Document) error {
			status, err := git(ctx, wtDir, "", "status", "--porcelain")
			copied := branch == usecase.CopyBranch(name)
			clean := copied || err == nil && strings.TrimSpace(status) == ""
			own, err := git(ctx, project, "", "rev-list", "--max-count=1", "refs/heads/"+branch, "--not", "--exclude="+branch, "--branches", "--remotes", "--tags", "HEAD")
			merged := err == nil && strings.TrimSpace(own) == ""
			if !merged {
				out.Unmerged = append(out.Unmerged, branch)
			}
			dropWorktree, dropBranch := pruneIdle(clean, merged, force)
			if !dropWorktree {
				return nil
			}
			makeDeletable(wtDir)
			if _, err := git(ctx, project, "", "worktree", "remove", "--force", "--", wtDir); err != nil {
				return err
			}
			out.Removed++
			_, _ = git(ctx, project, "", "worktree", "prune")
			if dropBranch {
				_, _ = git(ctx, project, "", "branch", "-D", "--", branch)
			}
			return nil
		}); err != nil {
			continue
		}
	}
	return out, nil
}
