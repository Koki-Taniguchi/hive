package private

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// A lease spans a single invocation. User profiles, grant files left by
// older versions and unmarked directories are never cleanup candidates.
const (
	AgyMarker = ".hive-temporary-agy-v1"
	MCPMarker = ".hive-temporary-mcp-v1"
)

func runMarker(name string) string {
	switch {
	case strings.HasPrefix(name, "agy-run-"):
		return AgyMarker
	case strings.HasPrefix(name, "mcp-run-"):
		return MCPMarker
	default:
		return ""
	}
}

// LeaseRun publishes a marker only after flock succeeds, before the caller
// writes any data. A scanner cannot observe a live, unlocked marker.
func LeaseRun(dir string) (*os.File, error) {
	marker := runMarker(filepath.Base(dir))
	if marker == "" || !filepath.IsAbs(dir) {
		return nil, ErrUnsafe
	}
	path := filepath.Join(dir, marker)
	lease, err := os.OpenFile(path+".pending", os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	// Linking a new name never replaces a prior marker, even after a crash.
	if err = syscall.Flock(int(lease.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
		err = os.Link(lease.Name(), path)
	}
	_ = os.Remove(lease.Name())
	if err != nil {
		lease.Close()
		return nil, err
	}
	return lease, nil
}

// Remove only after sensitive files are gone. If deletion fails halfway, a
// later collector still finds the marker and can finish removing the data.
func removeData(dir *os.Root, marker string) error {
	items, err := fs.ReadDir(dir.FS(), ".")
	if err != nil {
		return err
	}
	for _, item := range items {
		if item.Name() != marker {
			if err := dir.RemoveAll(item.Name()); err != nil {
				return err
			}
		}
	}
	return dir.Remove(marker)
}

func ReleaseRun(path string, lease *os.File) error {
	defer lease.Close()
	dir, err := os.OpenRoot(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	marker := runMarker(filepath.Base(path))
	if marker == "" || !matchesLease(dir, marker, lease) {
		return ErrUnsafe
	}
	if err := removeData(dir, marker); err != nil {
		return err
	}
	return os.Remove(path)
}

func matchesLease(dir *os.Root, marker string, lease *os.File) bool {
	info, err := dir.Lstat(marker)
	st, statErr := lease.Stat()
	return err == nil && statErr == nil && info.Mode().IsRegular() && os.SameFile(info, st) &&
		st.Size() == 0 && st.Mode().Perm() == 0600 && st.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid())
}

func ReapRuns(home string) error {
	if !filepath.IsAbs(home) {
		return ErrUnsafe
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		return err
	}
	defer root.Close()
	items, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return err
	}
	var failed error
	for _, item := range items {
		name := item.Name()
		marker := runMarker(name)
		if item.IsDir() && marker != "" {
			if err := reapOne(root, name, marker); err != nil && !errors.Is(err, fs.ErrNotExist) {
				failed = errors.Join(failed, err)
			}
		}
	}
	return failed
}

func reapOne(root *os.Root, name, marker string) error {
	info, err := root.Lstat(name)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return nil
	}
	dir, err := root.OpenRoot(name)
	if err != nil {
		return nil
	}
	defer dir.Close()
	file, err := dir.Lstat(marker)
	if err != nil || !file.Mode().IsRegular() {
		return nil
	}
	lease, err := dir.OpenFile(marker, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil
	}
	defer lease.Close()
	if !matchesLease(dir, marker, lease) || syscall.Flock(int(lease.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return nil
	}
	// Two collectors may both have opened the file before either got its lock.
	if !matchesLease(dir, marker, lease) {
		return nil
	}
	if err := removeData(dir, marker); err != nil {
		return err
	}
	return root.Remove(name)
}
