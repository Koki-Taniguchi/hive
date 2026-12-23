package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/terminal"
)

const (
	reloadGuardEnv  = "HIVE_RELOADED_BUILD"
	reloadNoticeEnv = "HIVE_RELOAD_NOTICE"
	osc7577TokenEnv = "OSC7577_TOKEN"
)

// binaryWatcher snapshots the executable that started this process and detects
// when an updated binary replaces it on disk (e.g. brew upgrade or go build).
type binaryWatcher struct {
	launchPath string
	startHash  string
	// The last hashed file. An unchanged one is not read again.
	seen     os.FileInfo
	seenHash string
}

func newBinaryWatcher() *binaryWatcher {
	exe, err := os.Executable()
	if err != nil || exe == "" {
		return nil
	}
	resolved, err := filepath.EvalSymlinks(exe)
	if err != nil {
		resolved = exe
	}
	hash, err := fileSHA256(resolved)
	if err != nil || hash == "" {
		return nil
	}
	// Preserve the original symlink path (e.g. /opt/homebrew/bin/hive) if it
	// exists and resolves to the same file, so symlink-swapping upgrades are
	// observed automatically.
	launch := resolved
	if len(os.Args) > 0 && os.Args[0] != "" {
		if candidate := resolveExecutable(os.Args[0]); candidate != "" {
			if target, err := filepath.EvalSymlinks(candidate); err == nil && target == resolved {
				launch = candidate
			}
		}
	}
	return &binaryWatcher{launchPath: launch, startHash: hash}
}

func fileSHA256(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || info.Mode()&0111 == 0 || info.Size() == 0 {
		return "", errors.New("binary unavailable or not executable")
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (w *binaryWatcher) hash(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if w.seen != nil && os.SameFile(w.seen, info) && w.seen.Size() == info.Size() && w.seen.ModTime().Equal(info.ModTime()) && w.seen.Mode() == info.Mode() {
		return w.seenHash, nil
	}
	h, err := fileSHA256(path)
	if err != nil {
		return "", err
	}
	w.seen, w.seenHash = info, h
	return h, nil
}

// Updated returns the executable path and its new SHA-256 when a different,
// executable binary is installed at the launch path (or PATH "hive").
func (w *binaryWatcher) Updated() (path, hash string, ok bool) {
	if w == nil || w.startHash == "" {
		return "", "", false
	}
	candidate := resolveExecutable(w.launchPath)
	if candidate == "" {
		return "", "", false
	}
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", "", false
	}
	h, err := w.hash(resolved)
	if err != nil || h == "" || h == w.startHash {
		return "", "", false
	}
	// Prevent any reload loop if the newly exec'd binary still observes the same hash.
	if os.Getenv(reloadGuardEnv) == h {
		return "", "", false
	}
	return candidate, h, true
}

func buildReloadArgs(argv0 string, s terminal.ReloadState) []string {
	args := []string{argv0}
	if s.Dir != "" {
		args = append(args, "-C", s.Dir)
	}
	if s.Orch {
		args = append(args, "--orch")
	} else {
		args = append(args, "--no-orch")
	}
	// A fresh reviewer cannot recover in-memory approval rules. Never
	// restore automatic decisions without those rules.
	if s.NoPersistent {
		args = append(args, "--no-persistent")
	}
	if !s.Orch && s.Provider != "" {
		args = append(args, "--provider", s.Provider)
		if s.Model != "" {
			args = append(args, "--model", s.Model)
		}
	}
	if s.Effort != "" {
		args = append(args, "--effort", string(s.Effort))
	}
	switch {
	case s.Dangerous:
		args = append(args, "--dangerous")
	case s.Plan:
		args = append(args, "--permission-mode", "plan")
	case s.Permission != "" && s.Permission != policy.Default:
		args = append(args, "--permission-mode", string(s.Permission))
	}
	if s.ThreadID != "" {
		args = append(args, "--resume", s.ThreadID)
	}
	return args
}

func buildReloadEnv(base []string, hash, resumeToken string) []string {
	env := make([]string, 0, len(base)+3)
	for _, kv := range base {
		if len(kv) > len(reloadGuardEnv)+1 && kv[:len(reloadGuardEnv)+1] == reloadGuardEnv+"=" {
			continue
		}
		if len(kv) > len(reloadNoticeEnv)+1 && kv[:len(reloadNoticeEnv)+1] == reloadNoticeEnv+"=" {
			continue
		}
		if len(kv) > len(osc7577TokenEnv)+1 && kv[:len(osc7577TokenEnv)+1] == osc7577TokenEnv+"=" {
			continue
		}
		env = append(env, kv)
	}
	env = append(env, reloadGuardEnv+"="+hash, reloadNoticeEnv+"=1")
	if resumeToken != "" {
		env = append(env, osc7577TokenEnv+"="+resumeToken)
	}
	return env
}

func (w *binaryWatcher) reload(s terminal.ReloadState, resumeToken string) error {
	bin, hash, ok := w.Updated()
	if !ok {
		return nil
	}
	argv := buildReloadArgs(bin, s)
	env := buildReloadEnv(os.Environ(), hash, resumeToken)
	idle.Close()
	exits.Wait()
	return syscall.Exec(bin, argv, env)
}
