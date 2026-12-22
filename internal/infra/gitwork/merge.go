package gitwork

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// WorktreeSummary reports files changed inside a child worktree relative to
// its starting base commit (including uncommitted edits and untracked files).
type WorktreeSummary struct {
	Worktree     string
	ChangedFiles []string
	DiffStat     string
}

// MergeResult describes the outcome of integrating a child worktree into its
// parent working directory.
type MergeResult struct {
	MergedFiles []string
	Conflicts   []string
	DiffStat    string
}

// gitInput runs git with stdin bytes and returns stdout without modifying the
// caller's working directory or Git environment.
func gitInput(ctx context.Context, dir, index string, stdin []byte, args ...string) (string, error) {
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
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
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
		return "", fmt.Errorf("git %s: %w %s", args[0], err, strings.TrimSpace(log.buffer.String()))
	}
	return strings.TrimSuffix(out.buffer.String(), "\n"), nil
}

// snapshotWorktreeTree writes a temporary Git tree object representing the
// child worktree's full current state (tracked edits, deletions, and untracked
// non-ignored files) without touching the worktree's real index or HEAD.
func (r Repository) snapshotWorktreeTree(ctx context.Context, wtDir string) (string, error) {
	if err := top(ctx, wtDir); err != nil {
		return "", err
	}
	if rel, err := filepath.Rel(wtDir, r.Home); err != nil || rel == "." || filepath.IsLocal(rel) {
		return "", errors.New("cannot snapshot a directory containing HIVE_HOME")
	}
	tmp, err := os.MkdirTemp(r.Home, "index-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	idx := filepath.Join(tmp, "index")
	baseHead, err := head(ctx, wtDir, "HEAD")
	if err != nil {
		return "", err
	}
	if _, err := git(ctx, wtDir, idx, "read-tree", baseHead); err != nil {
		return "", err
	}
	if _, err := git(ctx, wtDir, idx, "add", "-A", "--", "."); err != nil {
		return "", err
	}
	return git(ctx, wtDir, idx, "write-tree")
}

// Summarize returns the list of changed files and compact diff --stat for a
// managed child worktree relative to its starting base commit.
func (r Repository) Summarize(ctx context.Context, child domain.Thread) (WorktreeSummary, error) {
	summary, _, _, err := r.summarize(ctx, child)
	return summary, err
}

// summarize also returns the compared base commit and snapshot tree.
func (r Repository) summarize(ctx context.Context, child domain.Thread) (summary WorktreeSummary, baseCommit, tree string, err error) {
	ws := child.Workspace
	if ws.Directory == "" || ws.Branch == "" {
		return WorktreeSummary{}, "", "", nil
	}
	parent := filepath.Join(r.Home, "worktrees")
	if !filepath.IsAbs(r.Home) || filepath.Clean(ws.Directory) != ws.Directory || filepath.Dir(ws.Directory) != parent {
		return WorktreeSummary{}, "", "", errors.New("invalid managed worktree path")
	}
	baseRef := ws.Base
	if baseRef == "" {
		baseRef = "HEAD"
	}
	baseCommit, err = head(ctx, ws.Directory, baseRef)
	if err != nil {
		return WorktreeSummary{}, "", "", err
	}
	tree, err = r.snapshotWorktreeTree(ctx, ws.Directory)
	if err != nil {
		return WorktreeSummary{}, "", "", err
	}
	rawNames, err := git(ctx, ws.Directory, "", "diff-tree", "-r", "--name-only", "-z", baseCommit, tree)
	if err != nil {
		return WorktreeSummary{}, "", "", err
	}
	var files []string
	for part := range strings.SplitSeq(rawNames, "\x00") {
		if part != "" {
			files = append(files, part)
		}
	}
	slices.Sort(files)
	stat := ""
	if len(files) > 0 {
		stat, _ = git(ctx, ws.Directory, "", "diff", "--stat=80", baseCommit, tree)
	}
	return WorktreeSummary{
		Worktree:     ws.Directory,
		ChangedFiles: files,
		DiffStat:     strings.TrimSpace(stat),
	}, baseCommit, tree, nil
}

// Merge applies all changes from a managed child worktree (tracked edits,
// additions, deletions, and untracked files relative to its base commit) into
// targetDir atomically via git apply --check before mutating any file.
// On conflict, targetDir is left completely untouched and Conflicts lists the
// conflicting paths.
func (r Repository) Merge(ctx context.Context, targetDir string, child domain.Thread) (MergeResult, error) {
	if targetDir == "" {
		return MergeResult{}, errors.New("merge target directory is required")
	}
	if err := top(ctx, targetDir); err != nil {
		return MergeResult{}, err
	}
	summary, baseCommit, tree, err := r.summarize(ctx, child)
	if err != nil {
		return MergeResult{}, err
	}
	if len(summary.ChangedFiles) == 0 {
		return MergeResult{}, nil
	}
	patch, err := git(ctx, child.Workspace.Directory, "", "diff", "--binary", "--full-index", baseCommit, tree)
	if err != nil {
		return MergeResult{}, err
	}
	if patch == "" {
		return MergeResult{}, nil
	}
	patchBytes := []byte(patch + "\n")

	// Pre-flight check on target working tree without modifying any file.
	if _, checkErr := gitInput(ctx, targetDir, "", patchBytes, "apply", "--check"); checkErr == nil {
		if _, err := gitInput(ctx, targetDir, "", patchBytes, "apply"); err != nil {
			return MergeResult{}, err
		}
		return MergeResult{
			MergedFiles: summary.ChangedFiles,
			DiffStat:    summary.DiffStat,
		}, nil
	}

	// Strict patch failed (e.g. another parallel worker edited a nearby line
	// or targetDir has unrelated local edits). Try a pure in-object-store
	// 3-way merge using git merge-tree --write-tree against targetDir's current
	// full tree snapshot so targetDir is NEVER left with conflict markers.
	targetTree, err := r.snapshotWorktreeTree(ctx, targetDir)
	if err != nil {
		return MergeResult{}, err
	}
	// Create ephemeral commit objects (not attached to any ref) for merge-tree.
	baseTree, err := git(ctx, targetDir, "", "rev-parse", baseCommit+"^{tree}")
	if err != nil {
		return MergeResult{}, err
	}
	targetCommit, err := gitInput(ctx, targetDir, "", []byte("hive merge target\n"), "-c", "user.name=hive", "-c", "user.email=hive@local", "commit-tree", targetTree, "-p", baseCommit)
	if err != nil {
		return MergeResult{}, err
	}
	childCommit, err := gitInput(ctx, targetDir, "", []byte("hive merge child\n"), "-c", "user.name=hive", "-c", "user.email=hive@local", "commit-tree", tree, "-p", baseCommit)
	if err != nil {
		return MergeResult{}, err
	}
	mergedTree, mergeErr := git(ctx, targetDir, "", "merge-tree", "--write-tree", "--merge-base="+baseTree, targetCommit, childCommit)
	if mergeErr != nil {
		conflicts := parseMergeTreeConflicts(mergeErr.Error(), summary.ChangedFiles)
		return MergeResult{
			Conflicts: conflicts,
			DiffStat:  summary.DiffStat,
		}, errors.New("merge conflict; parent working tree left unchanged")
	}
	mergedTree = strings.TrimSpace(strings.Split(mergedTree, "\n")[0])
	resolvedPatch, err := git(ctx, targetDir, "", "diff", "--binary", "--full-index", targetTree, mergedTree)
	if err != nil {
		return MergeResult{}, err
	}
	if resolvedPatch == "" {
		return MergeResult{MergedFiles: summary.ChangedFiles, DiffStat: summary.DiffStat}, nil
	}
	resolvedBytes := []byte(resolvedPatch + "\n")
	if _, err := gitInput(ctx, targetDir, "", resolvedBytes, "apply", "--check"); err != nil {
		return MergeResult{Conflicts: summary.ChangedFiles, DiffStat: summary.DiffStat}, errors.New("merge conflict; parent working tree left unchanged")
	}
	if _, err := gitInput(ctx, targetDir, "", resolvedBytes, "apply"); err != nil {
		return MergeResult{}, err
	}
	return MergeResult{
		MergedFiles: summary.ChangedFiles,
		DiffStat:    summary.DiffStat,
	}, nil
}

func parseMergeTreeConflicts(msg string, fallback []string) []string {
	var out []string
	for line := range strings.SplitSeq(msg, "\n") {
		if _, after, ok := strings.Cut(line, "CONFLICT"); ok {
			if _, pathPart, ok2 := strings.Cut(after, " in "); ok2 {
				p := strings.TrimSpace(pathPart)
				if p != "" && !slices.Contains(out, p) {
					out = append(out, p)
				}
			}
		}
	}
	if len(out) == 0 {
		return slices.Clone(fallback)
	}
	slices.Sort(out)
	return out
}

// SummarizeWorktree adapts Summarize to the usecase.WorkspaceIntegrator port.
func (r Repository) SummarizeWorktree(ctx context.Context, child domain.Thread) (usecase.WorktreeSummary, error) {
	s, err := r.Summarize(ctx, child)
	return usecase.WorktreeSummary{Worktree: s.Worktree, ChangedFiles: s.ChangedFiles, DiffStat: s.DiffStat}, err
}

// MergeWorktree adapts Merge to the usecase.WorkspaceIntegrator port.
func (r Repository) MergeWorktree(ctx context.Context, targetDir string, child domain.Thread) (usecase.WorktreeMergeResult, error) {
	m, err := r.Merge(ctx, targetDir, child)
	return usecase.WorktreeMergeResult{MergedFiles: m.MergedFiles, Conflicts: m.Conflicts, DiffStat: m.DiffStat}, err
}
