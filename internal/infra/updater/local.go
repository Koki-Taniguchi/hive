// Package updater implements local installation checks and explicit updater
// invocations. It is deliberately unavailable through the server API.
package updater

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/upgrade"
)

type Local struct {
	Home   string
	PiDir  string
	Output io.Writer
}

func native(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var b [4]byte
	if _, err := io.ReadFull(f, b[:]); err != nil {
		return false
	}
	switch string(b[:]) {
	case "\x7fELF", "\xcf\xfa\xed\xfe", "\xfe\xed\xfa\xcf", "\xca\xfe\xba\xbe", "\xca\xfe\xba\xbf":
		return true
	}
	return false
}

func (l Local) Inspect(name string) (upgrade.Plan, error) {
	p := upgrade.Plan{Provider: name}
	path, err := exec.LookPath(name)
	if errors.Is(err, exec.ErrNotFound) {
		return p, upgrade.ErrMissing
	}
	if err != nil {
		return p, err
	}
	p.Path = path
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return p, err
	}
	info, err := os.Stat(real)
	if err != nil {
		return p, err
	}
	if !info.Mode().IsRegular() {
		return p, upgrade.ErrUnknown
	}
	i := upgrade.Installation{Name: name, Path: path, Resolved: real, Home: l.Home, Native: native(real)}
	i.Writable = info.Mode().Perm()&0200 != 0 && info.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid())
	if name == "pi" {
		i.PiDir = l.PiDir
		if i.PiDir == "" {
			i.PiDir = filepath.Join(l.Home, ".pi", "agent")
		}
		if fi, err := os.Lstat(filepath.Join(i.PiDir, "install", "current-version")); err == nil {
			i.ManagedPi = fi.Mode().IsRegular()
		}
	}
	p, err = i.Plan()
	if err != nil {
		return p, err
	}
	if _, err := exec.LookPath(p.Program); err != nil {
		return p, fmt.Errorf("updater unavailable: %w", err)
	}
	return p, nil
}

func (l Local) Execute(ctx context.Context, p upgrade.Plan) error {
	if !filepath.IsAbs(l.Home) || !filepath.IsAbs(p.Program) {
		return errors.New("absolute home and executable required")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, p.Program, p.Args...)
	cmd.Dir = l.Home
	cmd.Stderr = l.Output
	cmd.Stdout = l.Output
	cmd.Env = []string{"HOME=" + l.Home}
	for _, v := range os.Environ() {
		key, _, _ := strings.Cut(v, "=")
		switch key {
		case "USER", "LOGNAME", "PATH", "TMPDIR", "LANG", "LC_ALL", "LC_CTYPE", "XDG_DATA_HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "SSL_CERT_FILE", "SSL_CERT_DIR":
			cmd.Env = append(cmd.Env, v)
		}
	}
	if p.Provider == "pi" && l.PiDir != "" {
		cmd.Env = append(cmd.Env, "PI_CODING_AGENT_DIR="+l.PiDir)
	}
	cmd.WaitDelay = 3 * time.Second
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	err := cmd.Run()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}
