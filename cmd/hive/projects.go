package main

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"unicode/utf8"
)

// A positional directory is a shortcut for -C. If resolution then fails,
// report the path error instead of submitting it as a prompt.
type localProjects struct{}

func (localProjects) IsDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func (localProjects) Resolve(path string) (string, error) {
	if path == "" {
		path = "."
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	abs, err = filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || !utf8.ValidString(abs) {
		return "", errors.New("specify a valid project directory")
	}
	return abs, nil
}

// followLinks resolves the symlinks of a path whose last parts may not exist.
func followLinks(path string) (string, bool) {
	missing := ""
	for {
		real, err := filepath.EvalSymlinks(path)
		if err == nil {
			return filepath.Join(real, missing), true
		}
		// A link to a missing file fails, too, although the link exists.
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) || filepath.Dir(path) == path {
			return "", false
		}
		path, missing = filepath.Dir(path), filepath.Join(filepath.Base(path), missing)
	}
}

func canClearScreen(out io.Writer) bool {
	f, ok := out.(*os.File)
	return ok && terminalFile(f) && os.Getenv("TERM") != "dumb"
}
