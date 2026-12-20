// Package sysservice installs and manages the hive background service on macOS
// (launchd LaunchAgent) and Linux (systemd user unit) per OPS-01/OPS-02, and
// collects host health diagnostics for `hive doctor` (OPS-03).
package sysservice

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/service"
)

type Runner func(ctx context.Context, name string, args ...string) ([]byte, error)

// Manager manages OS-level background service files and lifecycle commands.
type Manager struct {
	OS          string
	UserHomeDir string
	HomeDir     string
	UID         int
	Run         Runner
}

func (m Manager) osName() string {
	if m.OS != "" {
		return m.OS
	}
	return runtime.GOOS
}

func (m Manager) userHome() (string, error) {
	if m.UserHomeDir != "" {
		return m.UserHomeDir, nil
	}
	return os.UserHomeDir()
}

func (m Manager) uid() int {
	if m.UID > 0 {
		return m.UID
	}
	return os.Getuid()
}

func (m Manager) run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if m.Run != nil {
		return m.Run(ctx, name, args...)
	}
	cmd := exec.CommandContext(ctx, name, args...)
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errBuf.String())
		if msg == "" {
			msg = err.Error()
		}
		return out.Bytes(), fmt.Errorf("%s %s: %s", name, strings.Join(args, " "), msg)
	}
	return out.Bytes(), nil
}

// UnitPath returns the OS-specific service definition path.
func (m Manager) UnitPath(label string) (string, error) {
	uh, err := m.userHome()
	if err != nil {
		return "", err
	}
	if label == "" {
		label = service.DefaultLaunchdLabel
	}
	switch m.osName() {
	case "darwin":
		return filepath.Join(uh, "Library", "LaunchAgents", label+".plist"), nil
	case "linux":
		return filepath.Join(uh, ".config", "systemd", "user", service.DefaultSystemdUnit), nil
	default:
		return "", fmt.Errorf("background OS service is unsupported on %s (use macOS launchd or Linux systemd)", m.osName())
	}
}

// EnvPath returns the owner-only service environment file path (<HIVE_HOME>/service.env).
func (m Manager) EnvPath() string {
	return filepath.Join(m.HomeDir, "service.env")
}

// Install renders and installs the background service unit and activates it (OPS-01).
func (m Manager) Install(ctx context.Context, cfg service.Config) (string, error) {
	cfg = cfg.Normalize()
	if cfg.HomeDir == "" {
		cfg.HomeDir = m.HomeDir
	}
	if cfg.EnvFile == "" {
		cfg.EnvFile = m.EnvPath()
	}
	unitPath, err := m.UnitPath(cfg.Label)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(unitPath), 0700); err != nil {
		return "", err
	}
	if err := os.MkdirAll(cfg.LogDir, 0700); err != nil {
		return "", err
	}
	if _, err := os.Stat(cfg.EnvFile); errors.Is(err, fs.ErrNotExist) {
		raw, err := service.RenderEnvFile(nil)
		if err != nil {
			return "", err
		}
		if err := os.WriteFile(cfg.EnvFile, []byte(raw), 0600); err != nil {
			return "", err
		}
	}

	var rendered string
	switch m.osName() {
	case "darwin":
		rendered, err = service.RenderLaunchdPlist(cfg)
	case "linux":
		rendered, err = service.RenderSystemdUnit(cfg)
	default:
		return "", fmt.Errorf("unsupported OS %q", m.osName())
	}
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(unitPath, []byte(rendered), 0600); err != nil {
		return "", err
	}

	switch m.osName() {
	case "darwin":
		target := fmt.Sprintf("gui/%d", m.uid())
		_, _ = m.run(ctx, "launchctl", "bootout", target+"/"+cfg.Label)
		if _, err := m.run(ctx, "launchctl", "bootstrap", target, unitPath); err != nil {
			return unitPath, err
		}
	case "linux":
		if _, err := m.run(ctx, "systemctl", "--user", "daemon-reload"); err != nil {
			return unitPath, err
		}
		if _, err := m.run(ctx, "systemctl", "--user", "enable", "--now", service.DefaultSystemdUnit); err != nil {
			return unitPath, err
		}
	}
	return unitPath, nil
}

// Uninstall stops and removes the background service unit (OPS-01).
func (m Manager) Uninstall(ctx context.Context, label string) error {
	if label == "" {
		label = service.DefaultLaunchdLabel
	}
	unitPath, err := m.UnitPath(label)
	if err != nil {
		return err
	}
	switch m.osName() {
	case "darwin":
		target := fmt.Sprintf("gui/%d/%s", m.uid(), label)
		_, _ = m.run(ctx, "launchctl", "bootout", target)
	case "linux":
		_, _ = m.run(ctx, "systemctl", "--user", "disable", "--now", service.DefaultSystemdUnit)
	}
	if err := os.Remove(unitPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if m.osName() == "linux" {
		_, _ = m.run(ctx, "systemctl", "--user", "daemon-reload")
	}
	return nil
}

// Restart restarts an installed background service (OPS-01).
func (m Manager) Restart(ctx context.Context, label string) error {
	if label == "" {
		label = service.DefaultLaunchdLabel
	}
	unitPath, err := m.UnitPath(label)
	if err != nil {
		return err
	}
	if _, err := os.Stat(unitPath); errors.Is(err, fs.ErrNotExist) {
		return errors.New("hive service is not installed; run 'hive service install' first")
	}
	switch m.osName() {
	case "darwin":
		target := fmt.Sprintf("gui/%d/%s", m.uid(), label)
		if _, err := m.run(ctx, "launchctl", "kickstart", "-k", target); err != nil {
			_, bootErr := m.run(ctx, "launchctl", "bootstrap", fmt.Sprintf("gui/%d", m.uid()), unitPath)
			if bootErr != nil {
				return err
			}
		}
	case "linux":
		if _, err := m.run(ctx, "systemctl", "--user", "restart", service.DefaultSystemdUnit); err != nil {
			return err
		}
	}
	return nil
}

// Status checks whether the OS service unit is installed and currently active.
func (m Manager) Status(ctx context.Context, label string) (installed bool, running bool, unitPath string, detail string) {
	if label == "" {
		label = service.DefaultLaunchdLabel
	}
	path, err := m.UnitPath(label)
	if err != nil {
		return false, false, "", err.Error()
	}
	if _, err := os.Stat(path); err != nil {
		return false, false, path, "not installed"
	}
	installed = true
	switch m.osName() {
	case "darwin":
		target := fmt.Sprintf("gui/%d/%s", m.uid(), label)
		out, err := m.run(ctx, "launchctl", "print", target)
		if err != nil {
			return true, false, path, "loaded=false"
		}
		text := string(out)
		running = strings.Contains(text, "state = running") || strings.Contains(text, "pid = ")
		return true, running, path, firstLine(text)
	case "linux":
		out, err := m.run(ctx, "systemctl", "--user", "is-active", service.DefaultSystemdUnit)
		state := strings.TrimSpace(string(out))
		if err == nil && state == "active" {
			return true, true, path, "active"
		}
		if state == "" {
			state = "inactive"
		}
		return true, false, path, state
	default:
		return true, false, path, "unsupported"
	}
}

// Protect updates memory protection bounds on the installed service (OPS-02).
func (m Manager) Protect(ctx context.Context, cfg service.Config, memHighMB, memMaxMB int) (string, error) {
	if memHighMB <= 0 && memMaxMB <= 0 {
		memHighMB = 2048
		memMaxMB = 4096
	}
	cfg.MemoryHighMB = memHighMB
	cfg.MemoryMaxMB = memMaxMB
	if cfg.ExtraEnv == nil {
		cfg.ExtraEnv = map[string]string{}
	}
	if memMaxMB > 0 {
		cfg.ExtraEnv["GOMEMLIMIT"] = strconv.Itoa(memMaxMB) + "MiB"
	}
	return m.Install(ctx, cfg)
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(line)
}
