package mcpdir

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

func binding(t *testing.T) (Binder, agent.Request) {
	t.Helper()
	return Binder{Home: t.TempDir(), Executable: "/apps/Hive test/hive"}, agent.Request{Key: "run", Grant: agent.Grant{Run: "run", Secret: "do-not-forward"}}
}

func TestPrivateGrantsAndPiDirectory(t *testing.T) {
	b, r := binding(t)
	original := t.TempDir()
	for _, name := range []string{"auth.json", "models.json", "mcp.json"} {
		if err := os.WriteFile(filepath.Join(original, name), []byte("user-data"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, binary := range []string{"codex", "pi"} {
		set, close, err := b.Bind(t.Context(), r, binary, []string{"PI_CODING_AGENT_DIR=" + original})
		if err != nil {
			t.Fatal(err)
		}
		srv := set.Servers["hive"]
		dir := srv.Args[3]
		if srv.Command != b.Executable || strings.Contains(strings.Join(srv.Args, " "), r.Grant.Secret) {
			t.Fatal(srv)
		}
		home, g, err := Read(dir)
		if err != nil || home != b.Home || g != r.Grant {
			t.Fatal(home, err)
		}
		if binary == "pi" {
			var got agent.ToolSet
			v, err := os.ReadFile(filepath.Join(set.PiDir, "mcp.json"))
			if err != nil || json.Unmarshal(v, &got) != nil || len(got.Servers) != 1 || got.Servers["hive"].Command != b.Executable || !strings.Contains(string(v), `"exposure":"direct","timeout":3600`) || strings.Contains(string(v), "user-data") || set.SessionDir != filepath.Join(home, "pi-sessions") {
				t.Fatal(string(v), err)
			}
			auth, err := os.Readlink(filepath.Join(set.PiDir, "auth.json"))
			if err != nil || auth != filepath.Join(original, "auth.json") {
				t.Fatal(auth, err)
			}
		}
		close()
		if _, _, err := Read(dir); err == nil {
			t.Fatal("expired session")
		}
	}
	v, err := os.ReadFile(filepath.Join(original, "mcp.json"))
	if err != nil || string(v) != "user-data" {
		t.Fatal(err)
	}
}

func TestInvalidConfiguration(t *testing.T) {
	b, r := binding(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := b.Bind(ctx, r, "codex", nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, _, err := b.Bind(t.Context(), agent.Request{}, "codex", nil); err == nil {
		t.Fatal("missing grant")
	}
	for _, env := range [][]string{nil, {"HOME=/h", "PI_CODING_AGENT_SESSION_DIR=relative"}} {
		if _, _, err := b.Bind(t.Context(), r, "pi", env); err == nil {
			t.Fatal(env)
		}
	}
	if files, err := os.ReadDir(b.Home); err != nil || len(files) != 0 {
		t.Fatal(files, err)
	}
	set, close, err := b.Bind(t.Context(), r, "pi", []string{"HOME=" + b.Home, "PI_CODING_AGENT_SESSION_DIR=/some/location"})
	if err != nil || set.SessionDir != "/some/location" {
		t.Fatal(set, err)
	}
	defer close()
	if err := configurePi(b.Home, filepath.Dir(set.PiDir), set, []string{"HOME=" + b.Home}); err == nil {
		t.Fatal("reused another session")
	}
	b.Home = filepath.Join(b.Home, "missing")
	if _, _, err := b.Bind(t.Context(), r, "pi", nil); err == nil {
		t.Fatal("invalid home")
	}

	// Custom resolver overrides stale executable paths cleanly.
	b2, r2 := binding(t)
	b2.Resolve = func(string) string { return "/opt/homebrew/bin/hive" }
	set2, close2, err := b2.Bind(t.Context(), r2, "codex", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer close2()
	if set2.Servers["hive"].Command != "/opt/homebrew/bin/hive" {
		t.Fatalf("resolved command = %q", set2.Servers["hive"].Command)
	}
}

func TestRejectUntrustedGrantFiles(t *testing.T) {
	b, r := binding(t)
	set, close, err := b.Bind(t.Context(), r, "codex", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer close()
	dir := set.Servers["hive"].Args[3]
	path := filepath.Join(dir, "grant.json")
	invalid := func(p string) {
		t.Helper()
		if _, _, err := Read(p); err == nil {
			t.Fatal(p)
		}
	}
	invalid("relative")
	invalid(b.Home)
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	invalid(dir)
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	invalid(dir)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	invalid(dir)
	if err := os.Symlink("x", path); err != nil {
		t.Fatal(err)
	}
	invalid(dir)
}
