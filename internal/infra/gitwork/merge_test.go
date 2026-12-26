package gitwork

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain"
)

func TestSummarizeAndMergeChildWorktrees(t *testing.T) {
	r, th := fixture(t, "sha1")
	ctx := t.Context()

	// Seed a multi-line file so two workers can modify disjoint sections cleanly.
	write(t, th.Project, "shared.txt", "line1\nline2\nline3\nline4\nline5\nline6\nline7\nline8\n")
	must(t, th.Project, "add", "shared.txt")
	commit(t, th.Project, "add shared")

	makeChild := func(id string) domain.Thread {
		ch := domain.Thread{
			ID:      id,
			Project: th.Project,
			Workspace: domain.Workspace{
				Base:      "HEAD",
				Branch:    "hive/" + id,
				Directory: filepath.Join(r.Home, "worktrees", id),
			},
		}
		if err := r.Prepare(ctx, ch, true); err != nil {
			t.Fatal(err)
		}
		return ch
	}

	// Worker A adds a new file and edits top of shared.txt.
	chA := makeChild("child-aaaa")
	write(t, chA.Dir(), "pkg_a.go", "package a\n")
	write(t, chA.Dir(), "shared.txt", "LINE1_A\nline2\nline3\nline4\nline5\nline6\nline7\nline8\n")

	// Worker B adds another file and edits bottom of shared.txt (3-way mergeable!).
	chB := makeChild("child-bbbb")
	write(t, chB.Dir(), "pkg_b.go", "package b\n")
	write(t, chB.Dir(), "shared.txt", "line1\nline2\nline3\nline4\nline5\nline6\nline7\nLINE8_B\n")

	// Worker C conflicts with Worker A on line 1 of shared.txt.
	chC := makeChild("child-cccc")
	write(t, chC.Dir(), "shared.txt", "LINE1_CONFLICT\nline2\nline3\nline4\nline5\nline6\nline7\nline8\n")

	sumA, err := r.Summarize(ctx, chA)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(sumA.ChangedFiles, []string{"pkg_a.go", "shared.txt"}) || sumA.DiffStat == "" {
		t.Fatalf("sumA = %+v", sumA)
	}

	// Merge Worker A cleanly via direct apply.
	resA, err := r.Merge(ctx, th.Project, chA)
	if err != nil || !slices.Equal(resA.MergedFiles, []string{"pkg_a.go", "shared.txt"}) || len(resA.Conflicts) != 0 {
		t.Fatalf("merge A = (%+v, %v)", resA, err)
	}

	// Merge Worker B cleanly via 3-way merge-tree fallback.
	resB, err := r.Merge(ctx, th.Project, chB)
	if err != nil || !slices.Equal(resB.MergedFiles, []string{"pkg_b.go", "shared.txt"}) || len(resB.Conflicts) != 0 {
		t.Fatalf("merge B = (%+v, %v)", resB, err)
	}
	gotShared, err := os.ReadFile(filepath.Join(th.Project, "shared.txt"))
	if err != nil {
		t.Fatal(err)
	}
	wantShared := "LINE1_A\nline2\nline3\nline4\nline5\nline6\nline7\nLINE8_B\n"
	if string(gotShared) != wantShared {
		t.Fatalf("shared.txt = %q, want %q", string(gotShared), wantShared)
	}

	// Merge Worker C fails closed: returns conflict without touching parent tree.
	resC, err := r.Merge(ctx, th.Project, chC)
	if err == nil || len(resC.Conflicts) == 0 || !slices.Contains(resC.Conflicts, "shared.txt") {
		t.Fatalf("expected conflict on shared.txt, got (%+v, %v)", resC, err)
	}
	afterConflict, err := os.ReadFile(filepath.Join(th.Project, "shared.txt"))
	if err != nil || string(afterConflict) != wantShared || strings.Contains(string(afterConflict), "<<<<<<<") {
		t.Fatalf("conflict corrupted parent tree: %q", string(afterConflict))
	}

	// Empty diff worktree merges as a clean no-op and adapter methods match.
	chEmpty := makeChild("child-empty")
	emptySum, err := r.SummarizeWorktree(ctx, chEmpty)
	if err != nil || len(emptySum.ChangedFiles) != 0 {
		t.Fatalf("empty sum = (%+v, %v)", emptySum, err)
	}
	emptyMerge, err := r.MergeWorktree(ctx, th.Project, chEmpty)
	if err != nil || len(emptyMerge.MergedFiles) != 0 || len(emptyMerge.Conflicts) != 0 {
		t.Fatalf("empty merge = (%+v, %v)", emptyMerge, err)
	}

	// File deletion in a child worktree merges cleanly into parent.
	chDel := makeChild("child-del")
	if err := os.Remove(filepath.Join(chDel.Dir(), "file")); err != nil {
		t.Fatal(err)
	}
	delRes, err := r.MergeWorktree(ctx, th.Project, chDel)
	if err != nil || !slices.Equal(delRes.MergedFiles, []string{"file"}) {
		t.Fatalf("delete merge = (%+v, %v)", delRes, err)
	}
	if _, err := os.Stat(filepath.Join(th.Project, "file")); !os.IsNotExist(err) {
		t.Fatalf("expected file to be deleted in parent, got err=%v", err)
	}

	// Invalid worktree path or empty target dir is rejected.
	badChild := chEmpty
	badChild.Workspace.Directory = filepath.Join(r.Home, "not-worktrees", "x")
	if _, err := r.Summarize(ctx, badChild); err == nil {
		t.Fatal("expected error for unmanaged worktree path")
	}
	if _, err := r.Merge(ctx, "", chA); err == nil {
		t.Fatal("expected error for empty target dir")
	}
}

func TestMergeNamesOnlyTheFilesInConflict(t *testing.T) {
	r, th := fixture(t, "sha1")
	for _, name := range []string{"shared in a.txt", "日本語.txt", "gone.txt"} {
		write(t, th.Project, name, "one\n")
	}
	must(t, th.Project, "add", ".")
	commit(t, th.Project, "shared")
	child := domain.Thread{ID: "child-1", Project: th.Project, Workspace: domain.Workspace{
		Base: "HEAD", Branch: "hive/child-1", Directory: filepath.Join(r.Home, "worktrees", "child-1"),
	}}
	do(t, r.Prepare(t.Context(), child, true))
	for dir, text := range map[string]string{th.Project: "parent\n", child.Dir(): "child\n"} {
		write(t, dir, "shared in a.txt", text)
		write(t, dir, "日本語.txt", text)
	}
	do(t, os.Remove(filepath.Join(th.Project, "gone.txt")))
	write(t, child.Dir(), "gone.txt", "edited\n")
	write(t, child.Dir(), "file", "only the child changed this\n")
	write(t, child.Dir(), "new", "new\n")
	before := tree(t, th.Project)
	got, err := r.Merge(t.Context(), th.Project, child)
	if err == nil || !slices.Equal(got.Conflicts, []string{"gone.txt", "shared in a.txt", "日本語.txt"}) {
		t.Fatalf("conflicts = %q, err = %v", got.Conflicts, err)
	}
	if tree(t, th.Project) != before {
		t.Fatal("the parent changed")
	}
}

// A snapshot shows none of these.
func TestUntouchedOverlooksNothing(t *testing.T) {
	r, th := fixture(t, "sha1")
	write(t, th.Project, ".gitignore", "*.log\n")
	must(t, th.Project, "add", ".")
	commit(t, th.Project, "ignore")
	for i, tc := range []struct {
		name      string
		change    func(dir string)
		untouched bool
	}{
		{"nothing", func(string) {}, true},
		{"new file", func(dir string) { write(t, dir, "new", "x") }, false},
		{"ignored file", func(dir string) { write(t, dir, "notes.log", "x") }, false},
		{"staged only", func(dir string) {
			write(t, dir, "file", "staged\n")
			must(t, dir, "add", "file")
			must(t, dir, "restore", "--source=HEAD", "--worktree", "file")
		}, false},
	} {
		id := fmt.Sprintf("child-%d", i)
		child := domain.Thread{ID: id, Project: th.Project, Workspace: domain.Workspace{
			Base: "HEAD", Branch: "hive/" + id, Directory: filepath.Join(r.Home, "worktrees", id),
		}}
		do(t, r.Prepare(t.Context(), child, true))
		tc.change(child.Dir())
		if got, err := r.Untouched(t.Context(), child); err != nil || got != tc.untouched {
			t.Errorf("%s: untouched = (%t, %v)", tc.name, got, err)
		}
	}
	if _, err := r.Untouched(t.Context(), domain.Thread{Project: t.TempDir()}); err == nil {
		t.Error("no error outside of a repository")
	}
}

// The usecase layer passes the commit that the child started from.
func TestMergeKeepsNewerCommitsOfTheParent(t *testing.T) {
	r, th := fixture(t, "sha1")
	start := must(t, th.Project, "rev-parse", "HEAD")
	child := domain.Thread{ID: "child-1", Project: th.Project, Workspace: domain.Workspace{
		Base: strings.TrimSpace(start), Branch: "hive/child-1", Directory: filepath.Join(r.Home, "worktrees", "child-1"),
	}}
	do(t, r.Prepare(t.Context(), child, true))
	write(t, child.Dir(), "from child", "x")
	must(t, child.Dir(), "add", ".")
	commit(t, child.Dir(), "child")
	write(t, th.Project, "from parent", "x")
	must(t, th.Project, "add", ".")
	commit(t, th.Project, "parent")
	got, err := r.Merge(t.Context(), th.Project, child)
	if err != nil || !slices.Equal(got.MergedFiles, []string{"from child"}) {
		t.Fatalf("merge = (%+v, %v)", got, err)
	}
	if _, err := os.Stat(filepath.Join(th.Project, "from parent")); err != nil {
		t.Fatal(err)
	}
}
