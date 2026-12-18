// Package private provides user-owned, atomically replaced JSON files for
// settings and credentials, and leased directories for provider runs.
package private

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const limit = 1 << 20

var ErrUnsafe = errors.New("unsafe hive directory, file or permissions")
var ErrInvalid = errors.New("invalid or oversized private JSON file")

type Store struct{ Dir string }

// A transaction operates on a single document. Holding one credential's
// refresh lock does not block any other server or conversation.
type Document struct {
	root *os.Root
	name string
}

func (s Store) open(name string) (Document, error) {
	if !filepath.IsAbs(s.Dir) || name == "" || name == "." || name == ".." || filepath.Base(name) != name || strings.HasPrefix(name, ".") {
		return Document{}, ErrUnsafe
	}
	if err := os.MkdirAll(s.Dir, 0700); err != nil {
		return Document{}, err
	}
	st, err := os.Lstat(s.Dir)
	if err != nil || !st.IsDir() || st.Mode().Perm()&0077 != 0 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return Document{}, ErrUnsafe
	}
	r, err := os.OpenRoot(s.Dir)
	return Document{root: r, name: name}, err
}

func (d Document) file(name string, flags int) (*os.File, error) {
	// Root.OpenFile resolves symbolic links within the root. The existing
	// entry must be a regular file. New files always use O_EXCL.
	if flags&os.O_CREATE == 0 {
		info, err := d.root.Lstat(name)
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, ErrUnsafe
		}
	}
	f, err := d.root.OpenFile(name, flags|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) || st.Sys().(*syscall.Stat_t).Nlink != 1 {
		f.Close()
		return nil, ErrUnsafe
	}
	return f, nil
}

func (d Document) Read(dst any) error {
	f, err := d.file(d.name, os.O_RDONLY)
	if err != nil {
		return err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return err
	}
	if len(raw) > limit || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return ErrInvalid
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(dst) != nil || dec.Decode(new(any)) != io.EOF {
		return ErrInvalid
	}
	return nil
}

func (s Store) Read(name string, dst any) error {
	d, err := s.open(name)
	if err != nil {
		return err
	}
	defer d.root.Close()
	return d.Read(dst)
}

// Locked serializes readers that intend to update, even across processes.
// Read-only clients see the old or new complete version without taking a lock.
func (s Store) Locked(ctx context.Context, name string, edit func(Document) error) error {
	d, err := s.open(name)
	if err != nil {
		return err
	}
	defer d.root.Close()
	lockName := "." + name + ".lock"
	lock, err := d.file(lockName, os.O_CREATE|os.O_EXCL|os.O_RDWR)
	// A concurrent first open may report ENOENT on macOS. Only retry
	// opening the existing inode, never a transaction or its callback.
	if errors.Is(err, fs.ErrExist) || errors.Is(err, fs.ErrNotExist) {
		lock, err = d.file(lockName, os.O_RDWR)
	}
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = acquire(ctx, lock); err != nil {
		return err
	}
	return edit(d)
}

func acquire(ctx context.Context, lock *os.File) error {
	var err error
	for {
		if err = ctx.Err(); err != nil {
			return err
		}
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func (d Document) sync() error {
	dir, err := d.root.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func (d Document) Write(v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil || len(raw) >= limit || bytes.Equal(raw, []byte("null")) {
		return ErrInvalid
	}
	name := "." + d.name + ".new"
	// A process may have died between fsync and rename. This path is reserved
	// under the same lock. Never follow or open the old temporary file.
	if err = d.root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := d.file(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY)
	if err != nil {
		return err
	}
	defer d.root.Remove(name)
	if _, err = f.Write(append(raw, '\n')); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err != nil || closeErr != nil {
		return errors.Join(err, closeErr)
	}
	if err = d.root.Rename(name, d.name); err != nil {
		return err
	}
	return d.sync()
}

func (d Document) Remove() error {
	if err := d.root.Remove(d.name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return d.sync()
}
