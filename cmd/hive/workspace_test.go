package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func gitProject(t *testing.T, w workspace) string {
	t.Helper()
	exe, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	isolate(t, w)
	if err = os.Symlink(exe, filepath.Join(w.bin, "git")); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(w.dir, "project")
	if err = os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "tracked"), []byte("before\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-b", "main", "--object-format=sha256"}, {"add", "tracked"}, {"-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "core.hooksPath=/dev/null", "commit", "-m", "initial"}} {
		cmd := exec.CommandContext(t.Context(), exe, args...)
		cmd.Dir = dir
		cmd.Env = []string{"HOME=" + w.dir, "PATH=" + w.bin}
		if v, err := cmd.CombinedOutput(); err != nil {
			t.Fatal(err, string(v))
		}
	}
	return dir
}

func TestThreadWorktreeAndGitCommands(t *testing.T) {
	w := setup(t)
	project := gitProject(t, w)
	ctx, cancel := context.WithTimeout(t.Context(), 18*time.Second)
	defer cancel()
	c := w.startClient(t, ctx, "thread", "start", "--worktree", "--json", "--request-id", "code", "--branch", "feature/one", "--base", "main", project, "hold-work")
	dir := filepath.Join(w.dir, "store", "worktrees", "code")
	for {
		if _, err := os.Stat(filepath.Join(dir, "hold-work")); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
	for name, body := range map[string]string{"tracked": "changed\n", "fresh": "new\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "release"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	turn := c.wait(t)
	if len(turn.After.Tree) != 64 || turn.After.Tree == turn.Before.Tree || turn.At.Directory != dir {
		t.Fatal(turn)
	}
	if v, err := os.ReadFile(filepath.Join(project, "tracked")); err != nil || string(v) != "before\n" {
		t.Fatal(err, string(v))
	}
	for _, tt := range []struct{ args, want string }{
		{"git diff code code", "+changed"}, {"git diff --source turn --path tracked --search changed --ignore-space code code", "+changed"},
		{"git diff --source commit --revision main code", "+before"}, {"git diff --source base code", "+changed"},
		{"git worktrees code", "refs/heads/feature/one"}, {"git branches code", "feature/one"}, {"git status code", "fresh"}, {"git commits code", "initial"},
		{"thread show code", "feature/one"}, {"thread search feature/one", dir}, {"git diff --json code", `"output"`},
	} {
		got := invoke(t, 0, strings.Fields(tt.args)...)
		if !strings.Contains(got, tt.want) {
			t.Fatal(tt, got)
		}
	}
	if got := invoke(t, 0, "git", "diff", "code", "code"); strings.Contains(got, "fresh") {
		t.Fatal(got)
	}
	invoke(t, 0, "thread", "move", "code", project)
	invoke(t, 1, "git", "diff", "code", "code")
	invoke(t, 0, "thread", "start", "--scratch", "--request-id", "solo", "hello")
	if v := invoke(t, 0, "thread", "show", "solo"); !strings.Contains(v, "/scratch/") {
		t.Fatal(v)
	}
}

func TestCaptureMainRequiresOptIn(t *testing.T) {
	w := setup(t)
	dir := gitProject(t, w)
	invoke(t, 0, "thread", "start", "--checkpoints", "--request-id", "first", dir, "ask")
	if got := invoke(t, 0, "git", "diff", "first", "first"); got != "" {
		t.Fatal(got)
	}
}
