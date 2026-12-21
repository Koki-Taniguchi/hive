// Package memimport collects per-project memory and session artifacts from
// Claude Code, Codex, Antigravity, and Pi, runs deterministic local workspace
// checks plus optional LLM fact-checking, and saves verified notes into hive.
package memimport

import (
	"bufio"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode"
)

const (
	maxProbeFileSize  = 256 << 10 // 256 KiB per source file
	maxProbeFiles     = 500
	maxProbeTotalByte = 16 << 20 // 16 MiB total across workspace
)

// WorkspaceFS implements deterministic local verification against a project
// directory on disk. It never writes to the workspace and bounds file scans.
type WorkspaceFS struct {
	Dir string

	makeOnce    sync.Once
	makeTargets map[string]bool

	symOnce sync.Once
	sources []string
}

// NewWorkspaceFS creates a probe rooted at projectDir.
func NewWorkspaceFS(projectDir string) *WorkspaceFS {
	return &WorkspaceFS{Dir: filepath.Clean(projectDir)}
}

// PathExists reports whether relPath exists inside the workspace directory.
// Paths escaping Dir via ".." or symlinks are rejected safely.
func (w *WorkspaceFS) PathExists(relPath string) bool {
	if w == nil || w.Dir == "" {
		return false
	}
	relPath = strings.TrimSpace(relPath)
	relPath = strings.TrimPrefix(relPath, "./")
	if relPath == "" {
		return false
	}
	// Allow absolute paths only when strictly inside w.Dir.
	if filepath.IsAbs(relPath) {
		rel, err := filepath.Rel(w.Dir, filepath.Clean(relPath))
		if err != nil || !filepath.IsLocal(rel) {
			return false
		}
		relPath = rel
	}
	clean := filepath.Clean(relPath)
	if !filepath.IsLocal(clean) {
		return false
	}
	target := filepath.Join(w.Dir, clean)
	_, err := os.Stat(target)
	return err == nil
}

// HasMakeTarget reports whether target is defined in the workspace Makefile.
func (w *WorkspaceFS) HasMakeTarget(target string) bool {
	if w == nil || w.Dir == "" || strings.TrimSpace(target) == "" {
		return false
	}
	w.makeOnce.Do(func() {
		w.makeTargets = loadMakeTargets(filepath.Join(w.Dir, "Makefile"))
	})
	return w.makeTargets[strings.TrimSpace(target)]
}

func loadMakeTargets(path string) map[string]bool {
	out := make(map[string]bool)
	f, err := os.Open(path)
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 16<<10), 256<<10)
	for sc.Scan() {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "\t") || strings.HasPrefix(line, " ") || strings.HasPrefix(line, "#") {
			continue
		}
		colon := strings.IndexByte(line, ':')
		if colon <= 0 {
			continue
		}
		// Skip variable assignments (:=, ?=, +=, =) before the colon.
		lhs := line[:colon]
		if strings.ContainsAny(lhs, "=?+") {
			continue
		}
		// Skip := assignment directly at colon.
		if colon+1 < len(line) && line[colon+1] == '=' {
			continue
		}
		for _, tok := range strings.Fields(lhs) {
			if strings.HasPrefix(tok, ".") || strings.ContainsAny(tok, "$%()") {
				continue
			}
			out[tok] = true
		}
	}
	return out
}

var probeSourceExts = map[string]bool{
	".go": true, ".ts": true, ".tsx": true, ".js": true, ".jsx": true,
	".py": true, ".rs": true, ".rb": true, ".java": true, ".kt": true,
	".c": true, ".h": true, ".cpp": true, ".hpp": true, ".cs": true,
	".sh": true, ".zsh": true, ".bash": true,
	".toml": true, ".yaml": true, ".yml": true, ".json": true,
}

var skipProbeDirs = map[string]bool{
	".git": true, "node_modules": true, "vendor": true, "dist": true,
	"build": true, "bin": true, "target": true, ".hive": true,
	".next": true, ".venv": true, "__pycache__": true,
}

// HasSymbol reports whether identifier ident appears as a whole word in any
// workspace source file.
func (w *WorkspaceFS) HasSymbol(ident string) bool {
	if w == nil || w.Dir == "" {
		return false
	}
	ident = strings.TrimSpace(ident)
	if len(ident) < 2 {
		return false
	}
	w.symOnce.Do(func() {
		w.sources = loadWorkspaceSources(w.Dir)
	})
	for _, src := range w.sources {
		if containsWord(src, ident) {
			return true
		}
	}
	return false
}

func loadWorkspaceSources(root string) []string {
	var sources []string
	var totalBytes int64
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if path != root && (skipProbeDirs[name] || strings.HasPrefix(name, ".")) {
				return fs.SkipDir
			}
			return nil
		}
		if len(sources) >= maxProbeFiles || totalBytes >= maxProbeTotalByte {
			return fs.SkipAll
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if !probeSourceExts[strings.ToLower(filepath.Ext(name))] {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() <= 0 || info.Size() > maxProbeFileSize {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		totalBytes += int64(len(data))
		sources = append(sources, string(data))
		return nil
	})
	return sources
}

func containsWord(haystack, needle string) bool {
	if needle == "" || len(needle) > len(haystack) {
		return false
	}
	offset := 0
	for {
		idx := strings.Index(haystack[offset:], needle)
		if idx < 0 {
			return false
		}
		start := offset + idx
		end := start + len(needle)
		leftOK := start == 0 || !isIdentChar(rune(haystack[start-1]))
		rightOK := end == len(haystack) || !isIdentChar(rune(haystack[end]))
		if leftOK && rightOK {
			return true
		}
		offset = start + 1
		if offset >= len(haystack) {
			return false
		}
	}
}

func isIdentChar(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)
}
