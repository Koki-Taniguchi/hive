package mentionfs

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const maxListedFiles = 4000

var skippedDirs = map[string]bool{
	".git": true, "node_modules": true, ".lake": true, ".gomutator": true,
	".tools": true, "vendor": true, "target": true, "dist": true, "build": true,
	"__pycache__": true, ".venv": true,
}

// ListFiles returns sorted relative file paths under dir for interactive file
// search popups, skipping common VCS and dependency directories.
func ListFiles(dir string) []string {
	if !filepath.IsAbs(dir) {
		return nil
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil
	}
	defer root.Close()

	var files []string
	_ = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if p == "." {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if skippedDirs[name] {
				return fs.SkipDir
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		files = append(files, filepath.ToSlash(p))
		if len(files) >= maxListedFiles {
			return fs.SkipAll
		}
		return nil
	})
	slices.Sort(files)
	return files
}

// MatchFiles filters pre-listed paths by space-separated case-insensitive
// tokens, preferring basename matches first.
func MatchFiles(paths []string, query string, limit int) []string {
	tokens := strings.Fields(strings.ToLower(query))
	var exact, rest []string
	for _, p := range paths {
		lower := strings.ToLower(p)
		ok := true
		for _, tok := range tokens {
			if !strings.Contains(lower, tok) {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		base := strings.ToLower(filepath.Base(p))
		if len(tokens) > 0 && strings.HasPrefix(base, tokens[0]) {
			exact = append(exact, p)
		} else {
			rest = append(rest, p)
		}
	}
	out := append(exact, rest...)
	if limit > 0 && len(out) > limit {
		return out[:limit]
	}
	return out
}
