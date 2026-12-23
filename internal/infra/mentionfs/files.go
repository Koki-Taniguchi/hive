// Package mentionfs reads explicitly selected files in the client's checkout.
package mentionfs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/Koki-Taniguchi/hive/internal/mention"
)

type Reader struct{}

var _ mention.Reader = Reader{}

var (
	errType    = errors.New("cannot attach symlinks or special files")
	errChanged = errors.New("file changed while attaching; select it again")
)

// Open each path component relative to the pinned parent. Never resolve a
// user-supplied path again from the process working directory.
func (Reader) Read(ctx context.Context, dir string, at mention.Location) (string, bool, error) {
	if err := at.Validate(); err != nil {
		return "", false, err
	}
	if !filepath.IsAbs(dir) {
		return "", false, mention.ErrDirectory
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", false, err
	}
	defer func() { root.Close() }()
	rest := filepath.ToSlash(at.Path)
	for {
		if err := ctx.Err(); err != nil {
			return "", false, err
		}
		part, tail, more := strings.Cut(rest, "/")
		info, err := root.Lstat(part)
		if err != nil {
			return "", false, err
		}
		if !more {
			return readEntry(ctx, root, part, info, at)
		}
		if !info.IsDir() {
			return "", false, errType
		}
		next, err := openChild(root, part, info)
		if err != nil {
			return "", false, err
		}
		root.Close()
		root, rest = next, tail
	}
}

func openChild(root *os.Root, name string, before os.FileInfo) (*os.Root, error) {
	next, err := root.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	after, err := next.Stat(".")
	if err != nil || !os.SameFile(before, after) {
		next.Close()
		return nil, errChanged
	}
	return next, nil
}

func readEntry(ctx context.Context, root *os.Root, name string, before os.FileInfo, at mention.Location) (string, bool, error) {
	if before.IsDir() {
		if at.First != 0 {
			return "", false, mention.ErrLines
		}
		return "", true, nil
	}
	if !before.Mode().IsRegular() {
		return "", false, errType
	}
	if before.Size() > 2<<30 || at.First == 0 && before.Size() > mention.MaxBytes {
		return "", false, mention.ErrSize
	}
	file, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", false, err
	}
	defer file.Close()
	if !unchanged(file, before) {
		return "", false, errChanged
	}
	body, err := mention.SelectText(ctx, file, at)
	if err != nil {
		return "", false, err
	}
	if !unchanged(file, before) {
		return "", false, errChanged
	}
	return body, false, nil
}

func unchanged(file *os.File, before os.FileInfo) bool {
	v, err := file.Stat()
	return err == nil && os.SameFile(before, v) && v.Size() == before.Size() && v.ModTime().Equal(before.ModTime())
}
