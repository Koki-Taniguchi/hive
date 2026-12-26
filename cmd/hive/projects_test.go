package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFollowLinks(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	work, outside := filepath.Join(dir, "work"), filepath.Join(dir, "outside")
	for _, d := range []string{work, outside} {
		if err := os.Mkdir(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for name, target := range map[string]string{"link": outside, "broken": filepath.Join(outside, "missing"), "loop": "loop"} {
		if err := os.Symlink(target, filepath.Join(work, name)); err != nil {
			t.Fatal(err)
		}
	}
	for path, want := range map[string]string{
		"": work, "new/deep/file": filepath.Join(work, "new/deep/file"), "link/new": filepath.Join(outside, "new"),
		"broken": "", "broken/new": "", "loop/new": "",
	} {
		if got, ok := followLinks(filepath.Join(work, path)); got != want || ok != (want != "") {
			t.Errorf("%q: %q %t, want %q", path, got, ok, want)
		}
	}
}

func TestLocalProjectResolution(t *testing.T) {
	t.Chdir(t.TempDir())
	cwd, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	cwd, err = filepath.EvalSymlinks(cwd)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir("repo", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("repo", "link"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("file", nil, 0600); err != nil {
		t.Fatal(err)
	}
	p := localProjects{}
	for _, name := range []string{"", ".", "repo", "link", filepath.Join(cwd, "link")} {
		want := cwd
		if name != "" && name != "." {
			want = filepath.Join(cwd, "repo")
		}
		got, err := p.Resolve(name)
		if err != nil || got != want || p.IsDir(name) != (name != "") {
			t.Fatal(name, got, want, err)
		}
	}
	for _, name := range []string{"file", "missing", "\x00"} {
		if got, err := p.Resolve(name); err == nil || got != "" || p.IsDir(name) {
			t.Fatal(name, got, err)
		}
	}
}

func TestDoNotClearRedirectedOutput(t *testing.T) {
	t.Setenv("TERM", "xterm")
	f, err := os.CreateTemp(t.TempDir(), "output")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	if canClearScreen(new(bytes.Buffer)) || canClearScreen(f) || canClearScreen(null) {
		t.Fatal("non-terminal must not receive escape codes")
	}
	if !sameFile(f, f) || sameFile(f, null) || sameFile(f, new(bytes.Buffer)) {
		t.Fatal("redirected errors are not on the same screen")
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if canClearScreen(f) || sameFile(f, f) {
		t.Fatal("closed file")
	}
}

func TestFileErrorsOmitTheSystemCall(t *testing.T) {
	w := setup(t)
	isolate(t, w)
	t.Chdir(w.dir)
	for line, want := range map[string]string{
		"-p --file nope.txt hi":              "hive: nope.txt: no such file or directory\n",
		"thread move id /nonexistent/dir":    "hive: /nonexistent: no such file or directory\n",
		"thread move --json id /nonexistent": `{"error":"/nonexistent: no such file or directory"}` + "\n",
		"workflow add --file nope.json":      "hive: nope.json: no such file or directory\n",
		"policy check nope.json":             "hive: cannot read managed policy nope.json: nope.json: no such file or directory\n",
	} {
		if got := invoke(t, 1, strings.Fields(line)...); got != want {
			t.Errorf("%s: %q", line, got)
		}
	}
}
