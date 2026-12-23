package stdio

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/infra/private"
	"github.com/Koki-Taniguchi/hive/internal/provider"
)

func agyFixture(t *testing.T) (home, root, profile string) {
	t.Helper()
	home = t.TempDir()
	root = filepath.Join(home, "private hive")
	profile = filepath.Join(home, ".gemini", "antigravity-cli")
	for _, path := range []string{root, profile} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	return
}
func commandAgy(home string) *exec.Cmd {
	return &exec.Cmd{Args: []string{"agy", "acp"}, Env: []string{"HOME=" + home, "ANTIGRAVITY_DATA_DIR=/prior", "LANG=C"}}
}
func runDir(t *testing.T, cmd *exec.Cmd, home string) string {
	t.Helper()
	i := slices.Index(cmd.Args, "--app-data-dir")
	if i < 0 || i+1 == len(cmd.Args) || !slices.Contains(cmd.Args, "--disable-telemetry") || slices.Contains(cmd.Env, "ANTIGRAVITY_DATA_DIR=/prior") {
		t.Fatal(cmd)
	}
	j := slices.Index(cmd.Args, "--gemini-dir")
	if j < 0 || cmd.Args[i+1] != agyData {
		t.Fatal(cmd)
	}
	return filepath.Join(home, cmd.Args[j+1])
}

func TestTemporaryAgyIsolationAndRecovery(t *testing.T) {
	home, root, profile := agyFixture(t)
	const token = "antigravity-oauth-token"
	for _, name := range []string{token, "history.jsonl", "settings.json"} {
		if err := os.WriteFile(filepath.Join(profile, name), []byte("unchanged"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var profileDirs []string
	for i := range 3 {
		cmd := commandAgy(home)
		run, err := isolateAgy(root, cmd)
		if err != nil {
			t.Fatal(err)
		}
		defer run.release()
		dir := runDir(t, cmd, home)
		if filepath.Dir(dir) != root || slices.Contains(profileDirs, dir) {
			t.Fatal(dir)
		}
		profileDirs = append(profileDirs, dir)
		target, err := os.Readlink(filepath.Join(dir, agyData, token))
		if err != nil || target != filepath.Join(profile, token) {
			t.Fatal(err, target)
		}
		if _, err = os.Stat(filepath.Join(dir, agyData, "settings.json")); !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(dir, agyData, "history.jsonl"), []byte("temporary"), 0600); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			cmd.ExtraFiles[0].Close()
		}
	}
	for name, mode := range map[string]os.FileMode{"unrelated": 0700, "agy-run-other": 0700, "agy-run-directory": 0700, "agy-run-invalid": 0700, "agy-run-public": 0755} {
		p := filepath.Join(root, name)
		if err := os.Mkdir(p, mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		if name == "agy-run-directory" {
			if err := os.Mkdir(filepath.Join(p, private.AgyMarker), 0700); err != nil {
				t.Fatal(err)
			}
		}
		if name == "agy-run-invalid" {
			if err := os.WriteFile(filepath.Join(p, private.AgyMarker), []byte("other"), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := private.ReapRuns(root); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(profileDirs[0]); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, path := range append(profileDirs[1:], "agy-run-other", "agy-run-public", "unrelated", "agy-run-invalid", "agy-run-directory") {
		if !filepath.IsAbs(path) {
			path = filepath.Join(root, path)
		}
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{token, "history.jsonl", "settings.json"} {
		if data, err := os.ReadFile(filepath.Join(profile, name)); err != nil || string(data) != "unchanged" {
			t.Fatal(err)
		}
	}
}

// Settings still apply, but nothing that starts MCP servers or adds skills.
func TestTemporaryAgyKeepsSettingsWithoutTools(t *testing.T) {
	home, root, _ := agyFixture(t)
	base := filepath.Join(home, ".gemini")
	for _, name := range []string{"GEMINI.md", "config/config.json", "config/hooks.json", "config/mcp_config.json", "config/skills/a/SKILL.md", "config/plugins/b/mcp_config.json"} {
		path := filepath.Join(base, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	run, err := isolateAgy(root, commandAgy(home))
	if err != nil {
		t.Fatal(err)
	}
	defer run.release()
	for name, kept := range map[string]bool{"GEMINI.md": true, "config/config.json": true, "config/hooks.json": true, "config/mcp_config.json": false, "config/skills": false, "config/plugins": false} {
		if _, err := os.Stat(filepath.Join(run.dir, name)); (err == nil) != kept {
			t.Error(name, err)
		}
	}
}

func TestAgyRequiresFreshLocalEvidence(t *testing.T) {
	root, other := t.TempDir(), t.TempDir()
	profile := filepath.Join(root, agyData)
	if err := os.Mkdir(profile, 0700); err != nil {
		t.Fatal(err)
	}
	if hasACPLog(filepath.Join(profile, "missing")) {
		t.Fatal("missing profile")
	}
	if err := os.WriteFile(filepath.Join(other, "acp-server-original.log"), []byte("untouched"), 0600); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(profile, "log")
	if err := os.Symlink(other, sub); err != nil {
		t.Fatal(err)
	}
	if hasACPLog(profile) {
		t.Fatal("accepted linked log folder")
	}
	if err := os.Remove(sub); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(sub, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(other, "acp-server-original.log"), filepath.Join(sub, "acp-server-fake.log")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(sub, "acp-server-mock.log"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"unrelated.log", "acp-server-1.txt"} {
		if err := os.WriteFile(filepath.Join(sub, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if hasACPLog(profile) {
		t.Fatal("accepted unrelated files")
	}
	log := filepath.Join(sub, "acp-server-probe.log")
	if err := os.WriteFile(log, nil, 0); err != nil {
		t.Fatal(err)
	}
	wire := agyStartup{Wire: NewLines(strings.NewReader("{}\n{}\n"), io.Discard), dir: root}
	if err := wire.Receive(new(any)); err != nil || wire.dir != "" {
		t.Fatal(err)
	}
	if err := os.Remove(log); err != nil {
		t.Fatal(err)
	}
	if err := wire.Receive(new(any)); err != nil {
		t.Fatal("rechecked after rotation", err)
	}
	if os.Geteuid() != 0 {
		if err := os.Chmod(sub, 0); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(sub, 0700)
		if hasACPLog(profile) {
			t.Fatal("accepted unreadable log folder")
		}
	}
}

func TestBadAgyProfile(t *testing.T) {
	home, root, profile := agyFixture(t)
	for _, path := range []string{"relative", filepath.Join(root, "missing")} {
		if private.ReapRuns(path) == nil {
			t.Fatal(path)
		}
		if _, err := isolateAgy(path, commandAgy(home)); err == nil {
			t.Fatal(path)
		}
	}
	if _, err := isolateAgy(root, commandAgy("relative")); err == nil {
		t.Fatal("no home")
	}
	if err := os.Mkdir(filepath.Join(profile, "antigravity-oauth-token"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := isolateAgy(root, commandAgy(home)); err == nil {
		t.Fatal("unsafe login")
	}
	if dirs, err := os.ReadDir(root); err != nil || len(dirs) != 0 {
		t.Fatal(dirs, err)
	}
}

func TestProcessOwnsTemporaryProfile(t *testing.T) {
	home, root, _ := agyFixture(t)
	for _, mode := range []string{"agyWait", "wait", "exit", "bad", "missing"} {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		c := launch(t, mode)
		c.TemporaryAgy = true
		c.Env = append(c.Env, "HOME="+home)
		if mode == "bad" {
			c.Env = append(c.Env, "HOME=relative")
		}
		if mode == "missing" {
			c.Binary = filepath.Join(home, "absent")
		}
		c.Args = append(c.Args, "--")
		err := (Process{PrivateDir: root}).Exchange(ctx, c, func(w provider.Wire) error {
			var ready struct{ Ready bool }
			if err := w.Receive(&ready); err != nil {
				return err
			}
			if !ready.Ready {
				t.Fatal("not ready")
			}
			if err := private.ReapRuns(root); err != nil {
				t.Fatal(err)
			}
			dirs, _ := os.ReadDir(root)
			if len(dirs) != 1 || !strings.HasPrefix(dirs[0].Name(), "agy-run-") {
				t.Fatal(dirs)
			}
			cancel()
			return io.ErrClosedPipe
		})
		if err == nil || mode == "agyWait" && !errors.Is(err, context.Canceled) || mode == "wait" && !strings.Contains(err.Error(), "refusing to start a session") {
			t.Fatal(mode, err)
		}
		if dirs, err := os.ReadDir(root); err != nil || len(dirs) != 0 {
			t.Fatal(dirs, err)
		}
	}
}

func TestReadOnlyAgyRunsInAnEmptyDirectory(t *testing.T) {
	home, root, _ := agyFixture(t)
	c := launch(t, "agyWait")
	c.TemporaryAgy, c.EmptyDir = true, true
	c.Env = append(c.Env, "HOME="+home)
	c.Args = append(c.Args, "--")
	err := (Process{PrivateDir: root}).Exchange(t.Context(), c, func(w provider.Wire) error {
		var ready struct{ Dir string }
		if err := w.Receive(&ready); err != nil {
			return err
		}
		dir := w.(interface{ Dir() string }).Dir()
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 0 || !strings.HasPrefix(dir, root) {
			t.Fatal(dir, entries, err)
		}
		if actual, err := filepath.EvalSymlinks(dir); err != nil || actual != ready.Dir {
			t.Fatal(actual, ready.Dir, err)
		}
		return os.WriteFile(filepath.Join(dir, "written"), nil, 0600)
	})
	if err != nil {
		t.Fatal(err)
	}
	if dirs, err := os.ReadDir(root); err != nil || len(dirs) != 0 {
		t.Fatal(dirs, err)
	}
}

func TestAgyLeasePublication(t *testing.T) {
	home, root, _ := agyFixture(t)
	for _, bad := range []string{root, filepath.Join(root, "agy-run-missing")} {
		if _, err := prepareAgyProfile(home, bad, commandAgy(home)); err == nil {
			t.Fatal("unsafe or absent profile")
		}
	}
	if _, err := private.LeaseRun(filepath.Join(root, "missing")); err == nil {
		t.Fatal("invalid parent")
	}
	if err := os.Mkdir(filepath.Join(root, private.AgyMarker), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := private.LeaseRun(root); err == nil {
		t.Fatal("replaced unrelated directory")
	}
	if _, err := isolateAgy(root+"/.", commandAgy(home)); err == nil {
		t.Fatal("noncanonical root")
	}
	if os.Geteuid() == 0 {
		t.Skip("permission checks require an unprivileged user")
	}
	dir := filepath.Join(root, "agy-run-unreadable")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, private.AgyMarker), nil, 0); err != nil {
		t.Fatal(err)
	}
	if err := private.ReapRuns(root); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, private.AgyMarker), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(root, 0700)
	if err := private.ReapRuns(root); err == nil {
		t.Fatal("failed cleanup wasn't reported")
	}
	if err := os.Chmod(dir, 0100); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0700)
	if err := private.ReapRuns(dir); err == nil {
		t.Fatal("unreadable root")
	}
}
