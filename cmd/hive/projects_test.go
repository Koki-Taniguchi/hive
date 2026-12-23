package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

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
