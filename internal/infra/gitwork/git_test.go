package gitwork

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

func fixture(t *testing.T, format string) (Repository, domain.Thread) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store, project := filepath.Join(base, "hive"), filepath.Join(base, "project with space")
	for _, path := range []string{store, project} {
		if err = os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", base)
	must(t, project, "init", "-b", "main", "--object-format="+format)
	write(t, project, "file", "one\n")
	write(t, project, ".gitignore", "ignored\n")
	must(t, project, "add", ".")
	commit(t, project, "initial")
	return Repository{Home: store}, domain.Thread{ID: "work", Project: project, Workspace: domain.Workspace{Base: "main", Branch: "hive/work", Directory: filepath.Join(store, "worktrees", "work")}}
}
func write(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}
func must(t *testing.T, dir string, args ...string) string {
	t.Helper()
	text, err := git(t.Context(), dir, "", args...)
	if err != nil {
		t.Fatal(args, err)
	}
	return text
}
func commit(t *testing.T, dir, title string) {
	t.Helper()
	must(t, dir, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", title)
}

func TestRealIsolatedSnapshots(t *testing.T) {
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			r, thread := fixture(t, format)
			ctx := t.Context()
			if err := r.Prepare(ctx, thread, true); err != nil {
				t.Fatal(err)
			}
			if err := r.Prepare(ctx, thread, false); err != nil {
				t.Fatal(err)
			}
			if err := r.Prepare(ctx, thread, true); err == nil {
				t.Fatal("re-used directory")
			}
			dir := thread.Dir()
			before, err := r.Capture(ctx, thread, "run", "before")
			if err != nil {
				t.Fatal(err)
			}
			write(t, dir, "file", "stage\n")
			must(t, dir, "add", "file")
			write(t, dir, "file", "changed\n")
			write(t, dir, "new", "untracked\n")
			write(t, dir, "ignored", "not included\n")
			staged := must(t, dir, "write-tree")
			after, err := r.Capture(ctx, thread, "run", "after")
			if err != nil || before.Head != after.Head || before.Tree == after.Tree || must(t, dir, "write-tree") != staged || must(t, dir, "show", ":file") != "stage" || must(t, dir, "rev-parse", "HEAD") != before.Head || must(t, thread.Project, "status", "--porcelain") != "" {
				t.Fatal(before, after, err)
			}
			if _, err = r.Capture(ctx, thread, "run", "after"); err == nil {
				t.Fatal("immutable ref replaced")
			}
			turn := domain.Turn{Before: before, After: after, At: policy.Anchor{Thread: thread.ID}}
			inspect := func(q domain.Inspection, want string) string {
				t.Helper()
				v, err := r.Inspect(ctx, thread, q, turn)
				if err != nil || !strings.Contains(v, want) {
					t.Fatal(q, v, err)
				}
				return v
			}
			q := domain.Inspection{Action: "diff", Source: "turn"}
			if got := inspect(q, "+changed"); strings.Contains(got, "untracked") {
				t.Fatal(got)
			}
			thread.Workspace.Checkpoints = true
			turn.After, err = r.Capture(ctx, thread, "full", "after")
			if err != nil {
				t.Fatal(err)
			}
			if got := inspect(q, "+untracked"); strings.Contains(got, "not included") {
				t.Fatal(got)
			}
			q.IgnoreSpace, q.Path, q.Search = true, "file", "changed"
			if got := inspect(q, "+changed"); got != "+changed" {
				t.Fatal(got)
			}
			inspect(domain.Inspection{Action: "status"}, "new")
			inspect(domain.Inspection{Action: "commits"}, "initial")
			inspect(domain.Inspection{Action: "branches"}, "hive/work")
			inspect(domain.Inspection{Action: "worktrees"}, dir)
			inspect(domain.Inspection{Action: "diff", Source: "working"}, "+changed")
			inspect(domain.Inspection{Action: "diff", Source: "base"}, "+changed")
			inspect(domain.Inspection{Action: "diff", Source: "commit", Revision: "main"}, "+one")
			must(t, dir, "switch", "--detach")
			if err = r.Prepare(ctx, thread, false); err == nil {
				t.Fatal("detached worktree accepted")
			}
		})
	}
}

// Git reads every worktree of a repository while adding one, and fails on
// another that is only half created. The wrapper rejects any overlap.
func TestConcurrentWorktreesAreAddedOneAtATime(t *testing.T) {
	r, first := fixture(t, "sha1")
	if err := r.Prepare(t.Context(), first, true); err != nil {
		t.Fatal(err)
	}
	exe, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	path := t.TempDir()
	t.Setenv("REAL_GIT", exe)
	t.Setenv("ADDING", filepath.Join(path, "adding"))
	write(t, path, "git", `#!/bin/sh
case " $* " in
  *" worktree add "*)
    mkdir "$ADDING" || exit 42
    sleep 0.1
    "$REAL_GIT" "$@"; code=$?
    rmdir "$ADDING"
    exit $code;;
esac
exec "$REAL_GIT" "$@"
`)
	if err = os.Chmod(filepath.Join(path, "git"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", path+string(os.PathListSeparator)+os.Getenv("PATH"))
	var wg sync.WaitGroup
	// A linked worktree shares its metadata with the main checkout.
	for i, project := range []string{first.Project, first.Dir(), first.Project, first.Dir()} {
		id := string(rune('a' + i))
		next := domain.Thread{ID: id, Project: project, Workspace: domain.Workspace{Base: "main", Branch: "hive/" + id, Directory: filepath.Join(r.Home, "worktrees", id)}}
		wg.Go(func() {
			if err := r.Prepare(t.Context(), next, true); err != nil {
				t.Error(id, err)
			}
		})
	}
	wg.Wait()
}

func TestDiffSeparatesRevisionAndLiteralFilenames(t *testing.T) {
	r, thread := fixture(t, "sha256")
	thread.Workspace = domain.Workspace{}
	dir := thread.Dir()
	write(t, dir, "HEAD", "file\n")
	write(t, dir, "-notes", "file\n")
	must(t, dir, "add", "--", "HEAD", "-notes")
	commit(t, dir, "add ambiguous paths")
	write(t, dir, "HEAD", "first change\n")
	write(t, dir, "-notes", "second change\n")
	for _, tc := range []struct {
		path          string
		first, second bool
	}{{"", true, true}, {"HEAD", true, false}, {"-notes", false, true}} {
		got, err := r.Inspect(t.Context(), thread, domain.Inspection{Action: "diff", Path: tc.path}, domain.Turn{})
		if err != nil || strings.Contains(got, "+first change") != tc.first || strings.Contains(got, "+second change") != tc.second {
			t.Error(tc, got, err)
		}
	}
}

func TestRejectUnmanagedPaths(t *testing.T) {
	r, th := fixture(t, "sha1")
	ctx := t.Context()
	for _, q := range []domain.Inspection{
		{Action: "other"}, {Action: "branches", Path: "x"}, {Action: "diff", Source: "x"}, {Action: "diff", Source: "turn"}, {Action: "diff", Source: "commit", Revision: "-R"},
		{Action: "diff", Source: "base", Revision: "missing"}, {Action: "diff", Path: "../outside"},
	} {
		if _, err := r.Inspect(ctx, domain.Thread{Project: th.Project}, q, domain.Turn{}); err == nil {
			t.Fatal(q)
		}
	}
	if _, err := r.Inspect(ctx, th, domain.Inspection{Action: "status"}, domain.Turn{}); err == nil {
		t.Fatal("absent root")
	}
	if _, err := r.Capture(ctx, th, "r", "x"); err == nil {
		t.Fatal("bad phase")
	}
	if _, err := r.Capture(ctx, th, "r", "before"); err == nil {
		t.Fatal("missing worktree")
	}
	if err := r.Prepare(ctx, th, false); err == nil {
		t.Fatal("missing worktree")
	}
	d := th
	d.Workspace = domain.Workspace{Directory: filepath.Join(r.Home, "scratch", "d"), Scratch: true}
	if err := r.Prepare(ctx, d, true); err != nil {
		t.Fatal(err)
	}
	if err := r.Prepare(ctx, d, true); err == nil {
		t.Fatal("existing scratch")
	}
	d.Workspace.Directory = filepath.Join(r.Home, "scratch", "..", "bad")
	if err := r.Prepare(ctx, d, true); err == nil {
		t.Fatal("invalid scratch")
	}
	if err := r.Prepare(ctx, domain.Thread{Project: "/no/such/directory"}, false); err == nil {
		t.Fatal("missing checkout")
	}
	d = th
	d.Project = r.Home
	if err := r.Prepare(ctx, d, true); err == nil {
		t.Fatal("missing git")
	}
	write(t, th.Project, "x", "file")
	subdir := filepath.Join(th.Project, "subdir")
	if err := os.Mkdir(subdir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := top(ctx, subdir); err == nil {
		t.Fatal("subdirectory")
	}
	local := domain.Thread{Project: th.Project}
	if _, err := (Repository{Home: subdir}).Capture(ctx, local, "id", "after"); err == nil {
		t.Fatal("nested HIVE_HOME")
	}
	missing := Repository{Home: filepath.Join(r.Home, "absent")}
	if _, err := missing.Capture(ctx, local, "id", "after"); err == nil {
		t.Fatal("no home")
	}
	if err := missing.Prepare(ctx, th, true); err == nil {
		t.Fatal("invalid parent")
	}
	d = th
	d.Workspace.Branch = "bad name"
	if err := r.Prepare(ctx, d, true); err == nil {
		t.Fatal("invalid branch")
	}
	d.Workspace.Branch = "valid"
	d.Workspace.Base = "missing"
	if err := r.Prepare(ctx, d, true); err == nil {
		t.Fatal("missing base")
	}
	parent := filepath.Dir(th.Dir())
	if err := os.Chmod(parent, 0755); err != nil {
		t.Fatal(err)
	}
	if err := r.Prepare(ctx, th, true); err == nil {
		t.Fatal("public parent")
	}
	if err := privateParent(filepath.Join(r.Home, "missing"), "scratch", filepath.Join(r.Home, "missing", "scratch", "x")); err == nil {
		t.Fatal("no managed parent")
	}
	c, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := git(c, th.Project, "", "status"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	buf := bounded{max: 2}
	if n, err := buf.Write([]byte("ok")); n != 2 || err != nil {
		t.Fatal(n, err)
	}
	if _, err := buf.Write([]byte("x")); err == nil {
		t.Fatal("response too large")
	}
}

func TestGitFailuresLeaveNoIndexOrPartialRef(t *testing.T) {
	r, th := fixture(t, "sha256")
	ctx := t.Context()
	if err := r.Prepare(ctx, th, true); err != nil {
		t.Fatal(err)
	}
	exe, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	path := t.TempDir()
	t.Setenv("REAL_GIT", exe)
	t.Setenv("HEAD_READ_MARK", filepath.Join(path, "head-read"))
	wrapper := filepath.Join(path, "git")
	write(t, path, "git", `#!/bin/sh
case " $* " in
  *" $FAIL_STEP "*)
    if [ -z "$FAIL_DIR" ] || [ "$FAIL_DIR" = "$PWD" ]; then
      if [ "$FAIL_STEP" != "HEAD^{commit}" ] || [ -f "$HEAD_READ_MARK" ]; then exit 42; fi
      : > "$HEAD_READ_MARK"
    fi;;
esac
exec "$REAL_GIT" "$@"
`)
	if err = os.Chmod(wrapper, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", path+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, stage := range []string{"rev-parse --verify", "read-tree", "add", "write-tree", "HEAD^{commit}", "update-ref"} {
		t.Setenv("FAIL_STEP", stage)
		if snap, err := r.Capture(ctx, th, "never", "before"); err == nil || snap != (domain.Snapshot{}) {
			t.Fatal(stage, snap, err)
		}
		if v := must(t, th.Dir(), "for-each-ref", "refs/hive"); v != "" {
			t.Fatal(v)
		}
		if entries, _ := filepath.Glob(filepath.Join(r.Home, "index-*")); len(entries) != 0 {
			t.Fatal(entries)
		}
	}
	t.Setenv("FAIL_STEP", "merge-base")
	if _, err = r.Inspect(ctx, th, domain.Inspection{Action: "diff", Source: "base"}, domain.Turn{}); err == nil {
		t.Fatal("unrelated branch")
	}
	for _, path := range []string{th.Project, th.Dir()} {
		t.Setenv("FAIL_STEP", "--git-common-dir")
		t.Setenv("FAIL_DIR", path)
		if err = r.Prepare(ctx, th, false); err == nil {
			t.Fatal(path)
		}
	}
}

func TestRemoveAndPruneChildWorktrees(t *testing.T) {
	r, th := fixture(t, "sha1")
	ctx := t.Context()
	if b := CurrentBranch(ctx, th.Project); b == "" {
		t.Fatal("expected current branch on test repo")
	}
	if b := CurrentBranch(ctx, t.TempDir()); b != "" {
		t.Fatalf("expected empty branch outside git repo, got %q", b)
	}

	child1 := domain.Thread{
		ID:      "child-1111",
		Project: th.Project,
		Workspace: domain.Workspace{
			Base:      "HEAD",
			Branch:    "hive/child-1111",
			Directory: filepath.Join(r.Home, "worktrees", "child-1111"),
		},
	}
	child2 := domain.Thread{
		ID:      "child-2222",
		Project: th.Project,
		Workspace: domain.Workspace{
			Base:      "HEAD",
			Branch:    "hive/child-2222",
			Directory: filepath.Join(r.Home, "worktrees", "child-2222"),
		},
	}
	childActive := domain.Thread{
		ID:      "child-3333",
		Project: th.Project,
		Workspace: domain.Workspace{
			Base:      "HEAD",
			Branch:    "hive/child-3333",
			Directory: filepath.Join(r.Home, "worktrees", "child-3333"),
		},
	}
	for _, ch := range []domain.Thread{child1, child2, childActive} {
		if err := r.Prepare(ctx, ch, true); err != nil {
			t.Fatal(err)
		}
	}
	write(t, child2.Dir(), "dirty.txt", "uncommitted\n")

	if err := r.Remove(ctx, child1); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(child1.Dir()); !os.IsNotExist(err) {
		t.Fatal("child1 worktree still exists")
	}

	n, err := r.PruneChildWorktrees(ctx, false, map[string]bool{"child-3333": true})
	if err != nil || n.Removed != 0 || n.Unmerged != nil {
		t.Fatalf("non-force prune = (%v, %v), want (0, nil)", n, err)
	}
	n, err = r.PruneChildWorktrees(ctx, true, map[string]bool{"child-3333": true})
	if err != nil || n.Removed != 1 || n.Unmerged != nil {
		t.Fatalf("force prune = (%v, %v), want (1, nil)", n, err)
	}
	if _, err := os.Stat(child2.Dir()); !os.IsNotExist(err) {
		t.Fatal("child2 worktree still exists after force prune")
	}
	if _, err := os.Stat(childActive.Dir()); err != nil {
		t.Fatal("active worktree should not be pruned")
	}
}

func TestPruneNeverDeletesUnmergedCommits(t *testing.T) {
	r, th := fixture(t, "sha1")
	ctx := t.Context()
	var children []domain.Thread
	for _, id := range []string{"child-ahead", "child-merged", "child-same"} {
		child := domain.Thread{ID: id, Project: th.Project, Workspace: domain.Workspace{
			Base: "HEAD", Branch: "hive/" + id, Directory: filepath.Join(r.Home, "worktrees", id),
		}}
		if err := r.Prepare(ctx, child, true); err != nil {
			t.Fatal(err)
		}
		children = append(children, child)
	}
	for _, child := range children[:2] {
		write(t, child.Dir(), child.ID, "work\n")
		must(t, child.Dir(), "add", ".")
		commit(t, child.Dir(), child.ID)
	}
	must(t, th.Project, "merge", "--ff-only", "hive/child-merged")
	check := func(force bool, removed int, ahead bool) {
		t.Helper()
		got, err := r.PruneChildWorktrees(ctx, force, nil)
		if err != nil || got.Removed != removed || !slices.Equal(got.Unmerged, []string{"hive/child-ahead"}) {
			t.Fatal(got, err)
		}
		if _, err := os.Stat(children[0].Dir()); (err == nil) != ahead {
			t.Fatal(err)
		}
		if text := must(t, th.Project, "branch", "--list", "hive/*", "--format=%(refname:short)"); strings.TrimSpace(text) != "hive/child-ahead" {
			t.Fatal(text)
		}
	}
	check(false, 2, true)
	check(true, 1, false)
	if text := must(t, th.Project, "show", "hive/child-ahead:child-ahead"); strings.TrimSpace(text) != "work" {
		t.Fatal(text)
	}
}

func TestDeleteWorktreeWithReadOnlyDirectories(t *testing.T) {
	r, th := fixture(t, "sha1")
	outside := t.TempDir()
	do(t, os.Chmod(outside, 0750))
	for id, remove := range map[string]func(domain.Thread) error{
		"child-1": func(child domain.Thread) error { return r.Remove(t.Context(), child) },
		"child-2": func(domain.Thread) error {
			_, err := r.PruneChildWorktrees(t.Context(), true, nil)
			return err
		},
	} {
		child := domain.Thread{ID: id, Project: th.Project, Workspace: domain.Workspace{
			Base: "HEAD", Branch: "hive/" + id, Directory: filepath.Join(r.Home, "worktrees", id),
		}}
		do(t, r.Prepare(t.Context(), child, true))
		cache := filepath.Join(child.Dir(), "cache", "mod")
		do(t, os.MkdirAll(cache, 0755))
		write(t, cache, "file", "x")
		do(t, os.Symlink(outside, filepath.Join(cache, "link")), os.Chmod(cache, 0555))
		t.Cleanup(func() { os.Chmod(cache, 0755) })
		if err := remove(child); err != nil {
			t.Error(id, err)
		}
		if _, err := os.Lstat(child.Dir()); !os.IsNotExist(err) {
			t.Error(id, "still exists", err)
		}
	}
	if fi, err := os.Stat(outside); err != nil || fi.Mode().Perm() != 0750 {
		t.Error("changed a directory outside the worktree", fi, err)
	}
}
