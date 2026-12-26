package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func isolate(t *testing.T, w workspace) {
	t.Helper()
	t.Setenv("PATH", w.bin)
	t.Setenv("HOME", w.dir)
	t.Setenv("HIVE_HOME", filepath.Join(w.dir, "store"))
	t.Setenv("PI_CODING_AGENT_DIR", "")
}

func invoke(t *testing.T, code int, args ...string) string {
	t.Helper()
	input, err := os.CreateTemp(t.TempDir(), "stdin")
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	var out, logs bytes.Buffer
	if n := execute(args, input, &out, &logs); n != code {
		t.Fatalf("%v returned %d, expected %d\n%s\n%s", args, n, code, out.String(), logs.String())
	}
	if code != 0 {
		return logs.String()
	}
	return out.String()
}

func TestLocalEntry(t *testing.T) {
	w := setup(t)
	isolate(t, w)
	if !strings.Contains(invoke(t, 0, "--help"), "hive upgrade") {
		t.Fatal("help")
	}
	if !strings.HasPrefix(invoke(t, 0, "--version"), "hive ") {
		t.Fatal("version")
	}
	if !strings.Contains(invoke(t, 1, "update"), "hive upgrade") {
		t.Fatal("wrong update command")
	}
	out := invoke(t, 0, "providers")
	if !strings.Contains(out, w.bin) || strings.Count(out, "not found") != 3 {
		t.Fatal(out)
	}
	invoke(t, 1, "serve", "bad")
	t.Setenv("HIVE_HOME", "")
	if dir, err := home(); err != nil || dir != filepath.Join(w.dir, ".hive") {
		t.Fatal(dir, err)
	}
	if got := invoke(t, 0, "thread", "list", "--json"); got != "[]\n" {
		t.Fatal(got)
	}
	invoke(t, 0, "memory", "set", "--project", w.dir, "name", "memo")
	if !strings.Contains(invoke(t, 0, "memory", "list", "--project", w.dir), "memo") {
		t.Fatal("missing note")
	}
	invoke(t, 0, "memory", "remove", "--project", w.dir, "name")
	t.Setenv("HIVE_HOME", "relative")
	invoke(t, 1, "thread", "list")
	invoke(t, 1, "upgrade", "pi")
	t.Setenv("HIVE_HOME", "")
	t.Setenv("HOME", "")
	if _, err := home(); err == nil {
		t.Fatal("missing home")
	}
	invoke(t, 1, "upgrade", "pi")
}
func TestHomeResolvesOnlyItsParent(t *testing.T) {
	w := setup(t)
	real, link := filepath.Join(w.dir, "real"), filepath.Join(w.dir, "link")
	for _, err := range []error{os.Mkdir(real, 0700), os.Symlink(real, link), os.Symlink(w.dir, filepath.Join(real, "other"))} {
		if err != nil {
			t.Fatal(err)
		}
	}
	for path, want := range map[string]string{
		filepath.Join(link, "store"): filepath.Join(real, "store"),
		// The journal refuses a home that is itself a symlink.
		filepath.Join(link, "other"):          filepath.Join(real, "other"),
		filepath.Join(link, "gone", ".", "x"): filepath.Join(link, "gone", "x"),
		string(filepath.Separator):            string(filepath.Separator),
	} {
		t.Setenv("HIVE_HOME", path)
		if got, err := home(); err != nil || got != want {
			t.Errorf("%s: got %s %v, want %s", path, got, err, want)
		}
	}
}

func TestWorktreeInAHomeBelowASymlink(t *testing.T) {
	w := setup(t)
	project := gitProject(t, w)
	link := filepath.Join(w.dir, "link")
	if err := os.Symlink(w.dir, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HIVE_HOME", filepath.Join(link, "store"))
	invoke(t, 0, "thread", "start", "--worktree", "--request-id", "root", project, "text")
	invoke(t, 0, "git", "status", "root")
}

func TestInvalidEndpointAndCorruptHome(t *testing.T) {
	w := setup(t)
	isolate(t, w)
	file := filepath.Join(w.dir, "unsafe")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HIVE_HOME", file)
	invoke(t, 1, "thread", "list")
	invoke(t, 1, "upgrade", "pi")
	dir := filepath.Join(w.dir, "data")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HIVE_HOME", dir)
	socket := filepath.Join(dir, "hive.sock")
	if err := os.WriteFile(socket, nil, 0600); err != nil {
		t.Fatal(err)
	}
	invoke(t, 1, "thread", "list")
	if !strings.Contains(invoke(t, 1, "serve"), "refusing") {
		t.Fatal("unsafe endpoint replacement")
	}
	if err := os.Remove(socket); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "transactions.jsonl"), []byte("invalid\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(invoke(t, 1, "thread", "list"), "journal") {
		t.Fatal("corruption was not reported")
	}
}

type brokenOutput struct{}

func (brokenOutput) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

func TestUpgradeEntry(t *testing.T) {
	w := upgradeEnv(t)
	isolate(t, w)
	invoke(t, 1, "upgrade", "--invalid")
	invoke(t, 1, "upgrade", "unknown")
	plan := invoke(t, 0, "upgrade", "--dry-run")
	for _, x := range []string{"claude update", "brew upgrade --cask codex", "agy update", "pi update --self --no-approve"} {
		if !strings.Contains(plan, x) {
			t.Fatal(plan)
		}
	}
	if !strings.Contains(invoke(t, 0, "upgrade", "--dry-run", "--json", "pi"), `"state":"planned"`) {
		t.Fatal("missing plan")
	}
	if got := actions(t, w); got != "" {
		t.Fatal("dry-run launched", got)
	}
	if !strings.Contains(invoke(t, 0, "upgrade", "agy"), "ok") || actions(t, w) != "agy update\n" {
		t.Fatal("fake updater did not run once")
	}
	var log bytes.Buffer
	if code := upgradeCLI(t.Context(), []string{"--dry-run", "--json"}, brokenOutput{}, &log); code != 1 || !strings.Contains(log.String(), "broken pipe") {
		t.Fatal(code, log.String())
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if code := upgradeCLI(ctx, []string{"--dry-run"}, &log, &log); code != 130 {
		t.Fatal(code)
	}
	if err := os.Remove(filepath.Join(w.bin, "pi")); err != nil {
		t.Fatal(err)
	}
	invoke(t, 1, "upgrade", "--dry-run", "pi")
}
