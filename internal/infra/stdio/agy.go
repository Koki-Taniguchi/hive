package stdio

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/infra/private"
	"github.com/Koki-Taniguchi/hive/internal/provider"
)

type agyProfile struct {
	dir   string
	lease *os.File
}

func (p *agyProfile) release() error { return private.ReleaseRun(p.dir, p.lease) }

// The isolated path is generated with a fresh lease and contains no logs
// when the child starts. agy opens its ACP log before replying to initialize.
// Check only its location, never its contents. A CLI that ignores the storage
// flag cannot proceed to session/new or receive any user conversation.
type agyStartup struct {
	provider.Wire
	dir  string
	work string
}

// Dir is the directory that the child runs in.
func (w *agyStartup) Dir() string { return w.work }

func (w *agyStartup) Receive(msg any) error {
	if err := w.Wire.Receive(msg); err != nil {
		return err
	}
	if w.dir != "" {
		if !hasACPLog(filepath.Join(w.dir, agyData)) {
			return errors.New("agy did not confirm the temporary profile, refusing to start a session")
		}
		w.dir = ""
	}
	return nil
}

func hasACPLog(path string) bool {
	root, err := os.OpenRoot(path)
	if err != nil {
		return false
	}
	defer root.Close()
	dir, err := root.Lstat("log")
	if err != nil || !dir.IsDir() {
		return false
	}
	entries, err := fs.ReadDir(root.FS(), "log")
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if entry.Type().IsRegular() && strings.HasPrefix(entry.Name(), "acp-server-") && strings.HasSuffix(entry.Name(), ".log") {
			return true
		}
	}
	return false
}

// Inside the run directory, laid out like ~/.gemini.
const agyData = "antigravity-cli"

// agy acp resolves --gemini-dir *relative to* $HOME, even when given an
// absolute path. Keep HOME unchanged so ordinary workspace commands still
// resolve the user's home. Never run against the default profile or issue a
// destructive "conversations clean" command.
func isolateAgy(root string, cmd *exec.Cmd) (*agyProfile, error) {
	var home string
	for _, entry := range cmd.Env {
		if v, ok := strings.CutPrefix(entry, "HOME="); ok {
			home = v
		}
	}
	if !filepath.IsAbs(root) || filepath.Clean(root) != root || !filepath.IsAbs(home) {
		return nil, errors.New("agy requires absolute HOME and hive data directories")
	}
	dir, err := os.MkdirTemp(root, "agy-run-")
	if err != nil {
		return nil, err
	}
	lease, err := prepareAgyProfile(filepath.Clean(home), dir, cmd)
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	return &agyProfile{dir: dir, lease: lease}, nil
}

func prepareAgyProfile(home, dir string, cmd *exec.Cmd) (*os.File, error) {
	run, err := filepath.Rel(home, dir)
	if err != nil || filepath.Join(home, run) != dir || !strings.HasPrefix(filepath.Base(run), "agy-run-") {
		return nil, errors.New("cannot isolate agy conversation storage")
	}
	lease, err := private.LeaseRun(dir)
	if err != nil {
		return nil, err
	}
	if err := linkAgyProfile(filepath.Join(home, ".gemini"), dir); err != nil {
		lease.Close()
		return nil, err
	}
	// The child also holds the lease. If hive crashes, another invocation
	// cannot collect the profile while its original worker is alive.
	cmd.ExtraFiles = append(cmd.ExtraFiles, lease)
	cmd.Args = append(cmd.Args, "--gemini-dir", run, "--app-data-dir", agyData, "--disable-telemetry")
	cmd.Env = slices.DeleteFunc(cmd.Env, func(pair string) bool { return strings.HasPrefix(pair, "ANTIGRAVITY_DATA_DIR=") })
	return lease, nil
}

// linkAgyProfile reuses the native sign-in and settings. No tokens are read or
// copied by hive. Never link conversations, summaries, logs or history, nor
// anything that brings in MCP servers or skills: those come from hive.
func linkAgyProfile(base, dir string) error {
	const auth, config = "antigravity-oauth-token", "config"
	for _, name := range []string{agyData, config} {
		if err := os.Mkdir(filepath.Join(dir, name), 0700); err != nil {
			return err
		}
	}
	source := filepath.Join(base, agyData, auth)
	info, err := os.Stat(source)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return err
	case !info.Mode().IsRegular():
		return errors.New("invalid agy sign-in file")
	default:
		if err := os.Symlink(source, filepath.Join(dir, agyData, auth)); err != nil {
			return err
		}
	}
	links := []string{"GEMINI.md"}
	entries, err := os.ReadDir(filepath.Join(base, config))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, entry := range entries {
		switch entry.Name() {
		case "mcp_config.json", "plugins", "skills", "skills.json", "plugins.json":
		default:
			links = append(links, filepath.Join(config, entry.Name()))
		}
	}
	for _, name := range links {
		if _, err := os.Stat(filepath.Join(base, name)); err != nil {
			continue
		}
		if err := os.Symlink(filepath.Join(base, name), filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	return nil
}
