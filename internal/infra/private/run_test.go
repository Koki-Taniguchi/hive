package private

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func makeRun(t *testing.T, base, pattern string) (string, *os.File) {
	t.Helper()
	dir, err := os.MkdirTemp(base, pattern)
	if err != nil {
		t.Fatal(err)
	}
	file, err := LeaseRun(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { file.Close() })
	return dir, file
}

func TestIndependentRunsAndConcurrentCollectors(t *testing.T) {
	home := t.TempDir()
	keep := filepath.Join(t.TempDir(), "original")
	if err := os.WriteFile(keep, []byte("user"), 0600); err != nil {
		t.Fatal(err)
	}
	live := make(map[string]*os.File)
	var closed []string
	for i := range 12 {
		dir, file := makeRun(t, home, []string{"agy-run-", "mcp-run-"}[i%2])
		if _, err := LeaseRun(dir); err == nil {
			t.Fatal("overwrote live lease")
		}
		if err := os.Symlink(keep, filepath.Join(dir, "login")); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(dir, "pi"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "pi", "mcp.json"), []byte("secret"), 0600); err != nil {
			t.Fatal(err)
		}
		if i%3 == 0 {
			file.Close()
			closed = append(closed, dir)
		} else {
			live[dir] = file
		}
	}
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			if err := ReapRuns(home); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	for _, dir := range closed {
		if _, err := os.Lstat(dir); !os.IsNotExist(err) {
			t.Fatal("not removed", dir, err)
		}
	}
	for dir, file := range live {
		if b, err := os.ReadFile(filepath.Join(dir, "pi", "mcp.json")); err != nil || string(b) != "secret" {
			t.Fatal("live run", err)
		}
		if err := ReleaseRun(dir, file); err != nil {
			t.Fatal(err)
		}
	}
	if entries, err := os.ReadDir(home); err != nil || len(entries) != 0 {
		t.Fatal(entries, err)
	}
	if b, err := os.ReadFile(keep); err != nil || string(b) != "user" {
		t.Fatal("symlink target", err)
	}
}

func TestRunOwnershipAndMalformedMarkers(t *testing.T) {
	home := t.TempDir()
	if ReapRuns("relative") == nil || ReapRuns(filepath.Join(home, "missing")) == nil {
		t.Fatal("unsafe root")
	}
	for _, p := range []string{"mcp-run-rel", filepath.Join(home, "other"), filepath.Join(home, "mcp-run-missing")} {
		if _, err := LeaseRun(p); err == nil {
			t.Fatal(p)
		}
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(home, "agy-run-link")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"mcp-run-public", "agy-run-marker", "mcp-run-absent", "mcp-run-empty", "mcp-run-link", "other"} {
		dir := filepath.Join(home, name)
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, runMarker(name))
		switch name {
		case "mcp-run-public":
			if err := os.Chmod(dir, 0755); err != nil {
				t.Fatal(err)
			}
		case "mcp-run-link":
			if err := os.Symlink(home, path); err != nil {
				t.Fatal(err)
			}
		case "agy-run-marker":
			if err := os.WriteFile(path, []byte("different"), 0600); err != nil {
				t.Fatal(err)
			}
		case "mcp-run-empty":
			if err := os.WriteFile(path, nil, 0); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := ReapRuns(home); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(home); err != nil || len(entries) != 7 {
		t.Fatal(entries, err)
	}
	one, f := makeRun(t, home, "mcp-run-")
	two, g := makeRun(t, home, "mcp-run-")
	if !errors.Is(ReleaseRun(one, g), ErrUnsafe) {
		t.Fatal("crossed lease")
	}
	if err := os.RemoveAll(two); err != nil {
		t.Fatal(err)
	}
	if ReleaseRun(two, f) == nil {
		t.Fatal("lost directory")
	}
}

func TestClosedDirectoryDoesNotRemoveAnything(t *testing.T) {
	path, file := makeRun(t, t.TempDir(), "mcp-run-")
	dir, err := os.OpenRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	dir.Close()
	if err := removeData(dir, MCPMarker); err == nil {
		t.Fatal("missing error")
	}
	if err := ReleaseRun(path, file); err != nil {
		t.Fatal(err)
	}
}

func TestFailedRemovalLeavesMarkerForNextStartup(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission denial needs non-root user")
	}
	home := t.TempDir()
	path, lease := makeRun(t, home, "mcp-run-")
	fail := filepath.Join(path, "private")
	if err := os.Mkdir(fail, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fail, "value"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(fail, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(fail, 0700)
	if ReleaseRun(path, lease) == nil || ReapRuns(home) == nil {
		t.Fatal("expected failed cleanup")
	}
	if _, err := os.Stat(filepath.Join(path, MCPMarker)); err != nil {
		t.Fatal("lost marker", err)
	}
	if err := os.Chmod(fail, 0700); err != nil {
		t.Fatal(err)
	}
	if err := ReapRuns(home); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	path, lease = makeRun(t, home, "agy-run-")
	if err := os.Chmod(path, 0100); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(path, 0700)
	if ReleaseRun(path, lease) == nil || ReapRuns(path) == nil {
		t.Fatal("unreadable directory")
	}
}
