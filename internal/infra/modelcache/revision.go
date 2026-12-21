package modelcache

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

// Revision tracks binary replacements, in-place updates and retargeted
// symlinks without launching the CLI, reading credentials or hashing large
// executables. Only the digest is persisted. Missing CLIs have no revision.
func Revision(provider string) (string, error) {
	path, err := exec.LookPath(provider)
	if errors.Is(err, exec.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	sum := sha256.New()
	add := func(path string) error {
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return os.ErrInvalid
		}
		st := info.Sys().(*syscall.Stat_t)
		fmt.Fprintf(sum, "%s\x00%d %d %d %d\n", path, st.Dev, st.Ino, info.Size(), info.ModTime().UnixNano())
		return nil
	}
	if err := add(resolved); err != nil {
		return "", err
	}
	// The managed Pi launcher stays in bin/ across upgrades. Its release
	// selector changes instead.
	if provider == "pi" {
		marker := filepath.Join(filepath.Dir(filepath.Dir(resolved)), "install", "current-version")
		if err := add(marker); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	return fmt.Sprintf("%x", sum.Sum(nil)), nil
}
