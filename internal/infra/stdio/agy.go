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
		if !hasACPLog(w.dir) {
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

// agy acp 1.5 resolves --app-data-dir *relative to* $HOME/.gemini, even
// when given an absolute path. Keep HOME unchanged so ordinary workspace
// commands still resolve the user's home. Never run against the default
// profile or issue a destructive "conversations clean" command.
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
	base := filepath.Join(home, ".gemini")
	dir, err := os.MkdirTemp(root, "agy-run-")
	if err != nil {
		return nil, err
	}
	lease, err := prepareAgyProfile(base, dir, cmd)
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	return &agyProfile{dir: dir, lease: lease}, nil
}
func prepareAgyProfile(base, dir string, cmd *exec.Cmd) (*os.File, error) {
	run, err := filepath.Rel(base, dir)
	if err != nil || filepath.Join(base, run) != dir || !strings.HasPrefix(filepath.Base(run), "agy-run-") {
		return nil, errors.New("cannot isolate agy conversation storage")
	}
	lease, err := private.LeaseRun(dir)
	if err != nil {
		return nil, err
	}
	// Reuse only the native sign-in. No tokens are read or copied by hive.
	// In particular, never link conversations, summaries, logs or history.
	const auth = "antigravity-oauth-token"
	source := filepath.Join(base, "antigravity-cli", auth)
	info, err := os.Stat(source)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		err = nil
	case err == nil && info.Mode().IsRegular():
		err = os.Symlink(source, filepath.Join(dir, auth))
	case err == nil:
		err = errors.New("invalid agy sign-in file")
	}
	if err != nil {
		lease.Close()
		return nil, err
	}
	// The child also holds the lease. If hive crashes, another invocation
	// cannot collect the profile while its original worker is alive.
	cmd.ExtraFiles = append(cmd.ExtraFiles, lease)
	cmd.Args = append(cmd.Args, "--app-data-dir", run, "--disable-telemetry")
	cmd.Env = slices.DeleteFunc(cmd.Env, func(pair string) bool { return strings.HasPrefix(pair, "ANTIGRAVITY_DATA_DIR=") })
	return lease, nil
}
