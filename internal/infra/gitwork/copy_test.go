package gitwork

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain"
)

func copyThread(t *testing.T, r Repository, project, dir, id string) domain.Thread {
	t.Helper()
	base, err := r.CopyBase(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	return domain.Thread{ID: id, Project: project, Workspace: domain.Workspace{
		Base: base, Branch: "hive/" + id + "-copy", Directory: filepath.Join(r.Home, "worktrees", id),
	}}
}

// tree describes every file below dir, except the metadata of a main checkout,
// which also holds the new branch.
func tree(t *testing.T, dir string) string {
	t.Helper()
	var out strings.Builder
	if err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && path == filepath.Join(dir, ".git") {
			return filepath.SkipDir
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		var body []byte
		switch {
		case fi.Mode().IsRegular():
			body, err = os.ReadFile(path)
		case fi.Mode().Type() == fs.ModeSymlink:
			var target string
			target, err = os.Readlink(path)
			body = []byte(target)
		}
		fmt.Fprintf(&out, "%q %s %x\n", path, fi.Mode(), sha256.Sum256(body))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func do(t *testing.T, errs ...error) {
	t.Helper()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
}

// edit makes every kind of change to the repository created by seed.
func edit(t *testing.T, dir string) {
	t.Helper()
	at := func(name string) string { return filepath.Join(dir, name) }
	write(t, dir, "file", "modified\n")
	write(t, dir, "staged", "staged\n")
	must(t, dir, "add", "staged")
	write(t, dir, "both", "index\n")
	must(t, dir, "add", "both")
	write(t, dir, "both", "working\n")
	do(t, os.Remove(at("deleted")), os.Remove(at("gone/only")), os.Remove(at("gone")))
	must(t, dir, "rm", "-q", "staged-delete")
	must(t, dir, "rm", "-q", "--cached", "uncached", "ignored-now")
	do(t, os.WriteFile(filepath.Join(must(t, dir, "rev-parse", "--path-format=absolute", "--git-common-dir"), "info", "exclude"), []byte("ignored-now\n"), 0600))
	write(t, dir, "ignored-now", "secret\n")
	do(t, os.Chmod(at("script"), 0755))
	// A link becomes a directory, a directory a link, and a directory a file.
	do(t, os.Remove(at("link")), os.Mkdir(at("link"), 0755))
	write(t, dir, "link/kept", "in the new directory\n")
	must(t, dir, "add", "link/kept")
	do(t, os.RemoveAll(at("dir")), os.Symlink("target", at("dir")))
	do(t, os.RemoveAll(at("tofile")))
	write(t, dir, "tofile", "now a file\n")
	do(t, os.Symlink("/outside/missing", at("newlink")))
	do(t, os.MkdirAll(at("new dir/日本語"), 0755))
	write(t, dir, "new dir/日本語/名前 with\nnewline\n", "untracked\n")
	write(t, dir, "tool", "#!/bin/sh\n")
	do(t, os.Chmod(at("tool"), 0750))
	write(t, dir, "ignored", "secret\n")
	write(t, dir, "big", "")
	do(t, os.Truncate(at("big"), maxUntracked+1))
	write(t, dir, "limit", "")
	do(t, os.Truncate(at("limit"), maxUntracked))
	do(t, os.Mkdir(at("nested"), 0755))
	must(t, at("nested"), "init")
	write(t, dir, "nested/file", "other repository\n")
}

func seed(t *testing.T, format string) (Repository, string) {
	t.Helper()
	r, th := fixture(t, format)
	dir := th.Project
	for _, name := range []string{"deleted", "staged-delete", "uncached", "ignored-now", "script", "both", "same"} {
		write(t, dir, name, name+"\n")
	}
	for _, name := range []string{"target", "dir", "tofile", "gone"} {
		do(t, os.Mkdir(filepath.Join(dir, name), 0755))
	}
	write(t, dir, "target/kept", "target\n")
	write(t, dir, "dir/kept", "old\n")
	write(t, dir, "tofile/old", "old\n")
	write(t, dir, "gone/only", "old\n")
	do(t, os.Symlink("target", filepath.Join(dir, "link")))
	// Git gives an unchanged file its usual mode in a new worktree.
	probe := filepath.Join(t.TempDir(), "probe")
	do(t, os.WriteFile(probe, nil, 0666))
	usual, err := os.Stat(probe)
	do(t, err)
	for name := range strings.SplitSeq(must(t, dir, "ls-files", "--cached", "--others"), "\n") {
		if name != "link" {
			do(t, os.Chmod(filepath.Join(dir, name), usual.Mode()))
		}
	}
	must(t, dir, "add", ".")
	commit(t, dir, "seed")
	return r, dir
}

func TestCopyHasTheCurrentFilesOfItsSource(t *testing.T) {
	for _, tc := range []struct {
		name, format string
		linked       bool
	}{{"main", "sha1", false}, {"linked", "sha256", true}} {
		t.Run(tc.name, func(t *testing.T) {
			r, project := seed(t, tc.format)
			dir := project
			if tc.linked {
				dir = filepath.Join(filepath.Dir(project), "linked")
				must(t, project, "worktree", "add", "-b", "feature", dir)
				write(t, dir, "same", "only on this branch\n")
				must(t, dir, "add", "same")
				commit(t, dir, "ahead")
			}
			edit(t, dir)
			index := must(t, dir, "rev-parse", "--path-format=absolute", "--git-path", "index")
			read := func() string {
				t.Helper()
				raw, err := os.ReadFile(index)
				do(t, err)
				return tree(t, dir) + string(raw)
			}
			before := read()
			objects, refs := tree(t, filepath.Join(project, ".git", "objects")), must(t, project, "for-each-ref")

			th := copyThread(t, r, project, dir, "child-1")
			if err := r.Copy(t.Context(), dir, th); err != nil {
				t.Fatal(err)
			}
			if read() != before {
				t.Fatal("the source changed")
			}
			if tree(t, filepath.Join(project, ".git", "objects")) != objects {
				t.Fatal("wrote Git objects")
			}
			if got := must(t, project, "for-each-ref", "--exclude=refs/heads/hive/child-1-copy"); got != refs {
				t.Fatal(got)
			}

			// Compare the files themselves, without Git.
			files := func(root string) string {
				var out strings.Builder
				for line := range strings.Lines(tree(t, root)) {
					line = strings.Replace(line, root, "", 1)
					skip := false
					for _, name := range []string{".git", "ignored", "ignored-now", "big", "nested"} {
						skip = skip || strings.HasPrefix(line, `"/`+name+`"`) || strings.HasPrefix(line, `"/`+name+`/`)
					}
					// The mode of a directory depends only on the umask.
					if !skip && !strings.HasPrefix(line, `"" `) && !strings.Contains(line, `" d`) {
						out.WriteString(line)
					}
				}
				return out.String()
			}
			if got, want := files(th.Dir()), files(dir); got != want || !strings.Contains(got, "newline") {
				t.Fatalf("copy:\n%s\nsource:\n%s", got, want)
			}
			for _, name := range []string{"ignored", "ignored-now", "big", "nested", "gone"} {
				if _, err := os.Lstat(filepath.Join(th.Dir(), name)); !os.IsNotExist(err) {
					t.Error(name, err)
				}
			}
			if got := must(t, th.Dir(), "diff", "--cached", "--name-only"); got != "" {
				t.Error("staged", got)
			}
			if got, want := must(t, th.Dir(), "diff", "HEAD", "--", "file", "both", "script", "deleted"), must(t, dir, "diff", "HEAD", "--", "file", "both", "script", "deleted"); got != want {
				t.Error(got, want)
			}

			do(t, r.Remove(t.Context(), th))
			if _, err := os.Lstat(th.Dir()); !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if got := must(t, project, "for-each-ref"); got != refs || strings.Contains(must(t, project, "worktree", "list"), "child-1") {
				t.Fatal(got)
			}
		})
	}
}

func TestCopyKeepsSubmodulesAndConflicts(t *testing.T) {
	r, project := seed(t, "sha1")
	sub := filepath.Join(project, "sub")
	do(t, os.Mkdir(sub, 0755))
	must(t, sub, "init")
	write(t, sub, "code", "1\n")
	must(t, sub, "add", ".")
	commit(t, sub, "one")
	must(t, project, "add", "sub")
	commit(t, project, "submodule")
	must(t, project, "switch", "-c", "other")
	write(t, project, "file", "theirs\n")
	must(t, project, "add", "file")
	commit(t, project, "theirs")
	must(t, project, "switch", "main")
	write(t, project, "file", "ours\n")
	must(t, project, "add", "file")
	commit(t, project, "ours")
	// Without an identity, Git stops before it merges anything.
	_, err := git(t.Context(), project, "", "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "merge", "other")
	if got := must(t, project, "status", "--porcelain"); err == nil || got != "UU file" {
		t.Fatal("no conflict", got, err)
	}
	write(t, sub, "code", "2\n")

	th := copyThread(t, r, project, project, "child-1")
	do(t, r.Copy(t.Context(), project, th))
	if got := must(t, th.Dir(), "status", "--porcelain"); got != " M file" {
		t.Fatalf("%q", got)
	}
	if got, err := os.ReadFile(filepath.Join(th.Dir(), "file")); err != nil || !strings.Contains(string(got), "<<<<<<<") {
		t.Fatal(string(got), err)
	}
}

func TestCopyBaseRefusesWhatCannotBeCopied(t *testing.T) {
	r, project := seed(t, "sha1")
	ctx := t.Context()
	empty := filepath.Join(filepath.Dir(project), "empty")
	do(t, os.Mkdir(empty, 0755))
	if _, err := r.CopyBase(ctx, empty); err == nil {
		t.Fatal("not a repository")
	}
	must(t, empty, "init")
	if _, err := r.CopyBase(ctx, empty); err == nil {
		t.Fatal("no commit")
	}
	if _, err := r.CopyBase(ctx, filepath.Join(project, "target")); err == nil {
		t.Fatal("subdirectory")
	}
	for _, home := range []string{project, filepath.Join(project, "target")} {
		if _, err := (Repository{Home: home}).CopyBase(ctx, project); err == nil {
			t.Fatal("contains HIVE_HOME")
		}
	}
	// The sandbox of the copy may write there.
	link := filepath.Join(t.TempDir(), "tmp")
	do(t, os.Symlink(filepath.Dir(project), link))
	for _, temp := range []string{link, project, r.Home} {
		if _, err := (Repository{Home: r.Home, Temp: []string{temp}}).CopyBase(ctx, project); err == nil {
			t.Fatal("copied from", temp)
		}
	}
	home := filepath.Join(t.TempDir(), "home")
	do(t, os.Symlink(r.Home, home))
	if _, err := (Repository{Home: home, Temp: []string{r.Home}}).CopyBase(ctx, project); err == nil {
		t.Fatal("missed a linked HIVE_HOME")
	}
	if _, err := (Repository{Home: r.Home, Temp: []string{t.TempDir(), "/missing"}}).CopyBase(ctx, project); err != nil {
		t.Fatal(err)
	}
}

func TestFailedCopyLeavesNothingBehind(t *testing.T) {
	r, project := seed(t, "sha1")
	edit(t, project)
	th := copyThread(t, r, project, project, "child-1")
	refs := must(t, project, "for-each-ref")
	exe, err := exec.LookPath("git")
	do(t, err)
	bin := t.TempDir()
	write(t, bin, "git", `#!/bin/sh
case " $* " in
  *" $FAIL_STEP "*)
    # Git creates the branch before it checks out the files.
    if [ "$FAIL_STEP" = "worktree add" ]; then "$REAL_GIT" branch "$LEFT_BRANCH" $LEFT_AT; fi
    exit 42;;
esac
exec "$REAL_GIT" "$@"
`)
	do(t, os.Chmod(filepath.Join(bin, "git"), 0700))
	t.Setenv("REAL_GIT", exe)
	t.Setenv("LEFT_BRANCH", th.Workspace.Branch)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	clean := func(step string) {
		t.Helper()
		if _, err := os.Lstat(th.Dir()); !os.IsNotExist(err) {
			t.Error(step, err)
		}
		if got := must(t, project, "for-each-ref"); got != refs || strings.Contains(must(t, project, "worktree", "list"), "child-1") {
			t.Error(step, got)
		}
	}
	for _, step := range []string{"worktree add", "diff --name-only", "ls-files"} {
		t.Setenv("FAIL_STEP", step)
		if err := r.Copy(t.Context(), project, th); err == nil {
			t.Fatal(step)
		}
		t.Setenv("FAIL_STEP", "none")
		clean(step)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := r.Copy(ctx, project, th); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	clean("canceled")

	// Never delete a branch with other work, even if it just appeared.
	t.Setenv("FAIL_STEP", "worktree add")
	t.Setenv("LEFT_AT", must(t, project, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit-tree", "-m", "other", "HEAD^{tree}"))
	if err := r.Copy(t.Context(), project, th); err == nil {
		t.Fatal("used the branch of another process")
	}
	t.Setenv("FAIL_STEP", "none")
	must(t, project, "rev-parse", "--verify", "refs/heads/"+th.Workspace.Branch)
	must(t, project, "branch", "-D", th.Workspace.Branch)

	must(t, project, "branch", th.Workspace.Branch)
	if err := r.Copy(t.Context(), project, th); err == nil {
		t.Fatal("used an existing branch")
	}
	must(t, project, "rev-parse", "--verify", "refs/heads/"+th.Workspace.Branch)
}

func TestLeftoverCopiesArePruned(t *testing.T) {
	r, project := seed(t, "sha1")
	edit(t, project)
	th := copyThread(t, r, project, project, "child-1")
	own := domain.Thread{ID: "child-2", Project: project, Workspace: domain.Workspace{
		Base: "HEAD", Branch: "hive/child-2", Directory: filepath.Join(r.Home, "worktrees", "child-2"),
	}}
	do(t, r.Copy(t.Context(), project, th), r.Prepare(t.Context(), own, true))
	write(t, own.Dir(), "work", "not saved elsewhere\n")
	readOnly := func() {
		t.Helper()
		do(t, os.MkdirAll(filepath.Join(th.Dir(), "cache", "mod"), 0755))
		write(t, th.Dir(), "cache/mod/file", "x")
		do(t, os.Chmod(filepath.Join(th.Dir(), "cache", "mod"), 0555))
	}
	readOnly()
	if got, err := r.PruneChildWorktrees(t.Context(), false, map[string]bool{"child-1": true}); err != nil || got.Removed != 0 {
		t.Fatal("removed a running copy", got, err)
	}
	got, err := r.PruneChildWorktrees(t.Context(), false, nil)
	if err != nil || got.Removed != 1 || got.Unmerged != nil {
		t.Fatal(got, err)
	}
	if _, err := os.Lstat(th.Dir()); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(own.Dir(), "work")); err != nil {
		t.Fatal(err)
	}
	if refs := must(t, project, "for-each-ref", "refs/heads/hive/child-1-copy"); refs != "" {
		t.Fatal(refs)
	}
	do(t, r.Copy(t.Context(), project, th))
	readOnly()
	do(t, r.Remove(t.Context(), th))
	if _, err := os.Lstat(th.Dir()); !os.IsNotExist(err) {
		t.Fatal(err)
	}

	// The copy may have been replaced. Leave the target of a link alone.
	other := t.TempDir()
	do(t, os.Chmod(other, 0750), os.Symlink(other, th.Dir()))
	makeDeletable(th.Dir())
	if fi, err := os.Stat(other); err != nil || fi.Mode().Perm() != 0750 {
		t.Fatal(fi, err)
	}
}

func TestCopyOfAStagedReplacementOfADirectory(t *testing.T) {
	r, dir := seed(t, "sha1")
	do(t, os.MkdirAll(filepath.Join(dir, "dir", "deep"), 0755))
	write(t, dir, "dir/deep/file", "old\n")
	must(t, dir, "add", ".")
	commit(t, dir, "deep")
	do(t, os.RemoveAll(filepath.Join(dir, "dir")), os.Symlink("target", filepath.Join(dir, "dir")))
	do(t, os.RemoveAll(filepath.Join(dir, "tofile")))
	write(t, dir, "tofile", "now a file\n")
	do(t, os.Remove(filepath.Join(dir, "same")), os.Mkdir(filepath.Join(dir, "same"), 0755))
	write(t, dir, "same/file", "now a directory\n")
	must(t, dir, "add", "-A")
	th := copyThread(t, r, dir, dir, "child-1")
	do(t, r.Copy(t.Context(), dir, th))
	if got, err := os.Readlink(filepath.Join(th.Dir(), "dir")); err != nil || got != "target" {
		t.Error(got, err)
	}
	for name, want := range map[string]string{"tofile": "now a file\n", "same/file": "now a directory\n", "target/kept": "target\n"} {
		if got, err := os.ReadFile(filepath.Join(th.Dir(), name)); err != nil || string(got) != want {
			t.Errorf("%s = %q, %v", name, got, err)
		}
	}
}
