// Package native provides read-only access to explicitly selected CLI history.
// It never writes to or launches the CLI. Native IDs, filenames and unrelated
// projects are not returned by JSON previews.
package native

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/catalog"
	"github.com/Koki-Taniguchi/hive/internal/transcript"
)

var ErrUnsafe = errors.New("expected a local session JSONL file owned by the current user")
var ErrMoved = errors.New("session changed since preview, run import --list again")

type Store struct{ Provider, Dir string }

func For(provider string, getenv func(string) string) (Store, error) {
	var base, config, sub string
	switch provider {
	case "claude":
		base, config, sub = getenv("CLAUDE_CONFIG_DIR"), ".claude", "projects"
	case "codex":
		base, config, sub = getenv("CODEX_HOME"), ".codex", "sessions"
	case "pi":
		base, config, sub = getenv("PI_CODING_AGENT_DIR"), ".pi/agent", "sessions"
		if v := getenv("PI_CODING_AGENT_SESSION_DIR"); v != "" {
			base, sub = v, ""
		}
	default:
		return Store{}, transcript.ErrProvider
	}
	if base == "" {
		base = filepath.Join(getenv("HOME"), config)
	}
	if !filepath.IsAbs(base) {
		return Store{}, errors.New("absolute provider data directory required")
	}
	return Store{Provider: provider, Dir: filepath.Join(base, sub)}, nil
}

type Entry struct {
	ID       string    `json:"id"`
	Title    string    `json:"title"`
	Messages int       `json:"messages"`
	Updated  time.Time `json:"updated,omitzero"`
	Recent   bool      `json:"recent,omitempty"`
	file     string
	digest   string
}

type Preview struct {
	Entries []Entry `json:"entries"`
	Skipped int     `json:"skipped"`
}

type sessionFiles interface {
	Lstat(string) (fs.FileInfo, error)
	OpenFile(string, int, fs.FileMode) (*os.File, error)
}

func (s Store) read(ctx context.Context, root sessionFiles, name, project string) (transcript.Session, error) {
	var none transcript.Session
	if !filepath.IsAbs(project) || !filepath.IsLocal(name) || filepath.Ext(name) != ".jsonl" {
		return none, ErrUnsafe
	}
	st, err := root.Lstat(name)
	if err != nil {
		return none, err
	}
	if !st.Mode().IsRegular() || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return none, ErrUnsafe
	}
	if st.Size() > transcript.MaxFile {
		return none, transcript.ErrSize
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return none, err
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil || !os.SameFile(st, actual) {
		return none, ErrMoved
	}
	v, err := transcript.ReadProject(ctx, s.Provider, f, project)
	if err != nil {
		return none, err
	}
	after, err := f.Stat()
	if err != nil || after.Size() != st.Size() || !after.ModTime().Equal(st.ModTime()) {
		return none, ErrMoved
	}
	return v, nil
}

// Supported CLI layouts use at most three date directories below the root.
// Nested Claude subagent histories are not independent conversations.
func (s Store) List(ctx context.Context, project string, now time.Time) (Preview, error) {
	result := Preview{Entries: []Entry{}}
	root, err := os.OpenRoot(s.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	defer root.Close()
	seen := make(map[string]bool)
	duplicates := make(map[string]bool)
	err = fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if e := ctx.Err(); e != nil {
			return e
		}
		if err != nil {
			return err
		}
		if name == "." {
			return nil
		}
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") || strings.Count(name, "/") >= 3 || s.Provider == "claude" && strings.Contains(name, "/") {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || filepath.Ext(name) != ".jsonl" || strings.HasPrefix(d.Name(), ".") || s.Provider == "claude" && strings.HasPrefix(d.Name(), "agent-") {
			return nil
		}
		doc, err := s.read(ctx, root, name, project)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if !errors.Is(err, transcript.ErrOtherProject) && !errors.Is(err, transcript.ErrEmpty) {
				result.Skipped++
			}
			return nil
		}
		v, err := doc.Select(transcript.Cursor{})
		if err != nil {
			result.Skipped++
			return nil
		}
		id := doc.Key(project)
		if seen[id] {
			duplicates[id] = true
			result.Skipped++
			return nil
		}
		seen[id] = true
		result.Entries = append(result.Entries, Entry{ID: id, file: name, digest: v.Cursor.Digest, Title: catalog.Title(doc.Opening()), Messages: doc.Count(), Updated: doc.Updated()})
		return nil
	})
	if err != nil {
		return Preview{}, err
	}
	result.Entries = slices.DeleteFunc(result.Entries, func(e Entry) bool { return duplicates[e.ID] })
	result.Skipped += len(duplicates)
	slices.SortFunc(result.Entries, func(a, b Entry) int {
		if c := b.Updated.Compare(a.Updated); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	if len(result.Entries) >= 3 {
		if info, err := os.Lstat(filepath.Join(project, ".git")); err == nil && (info.IsDir() || info.Mode().IsRegular()) {
			for i, v := range result.Entries {
				result.Entries[i].Recent = !v.Updated.Before(now.Add(-30*24*time.Hour)) && !v.Updated.After(now)
			}
		}
	}
	return result, nil
}

func (s Store) Load(ctx context.Context, project string, e Entry) (transcript.Session, error) {
	root, err := os.OpenRoot(s.Dir)
	if err != nil {
		return transcript.Session{}, err
	}
	defer root.Close()
	doc, err := s.read(ctx, root, e.file, project)
	if err != nil {
		return transcript.Session{}, err
	}
	v, err := doc.Select(transcript.Cursor{})
	if err != nil || doc.Key(project) != e.ID || v.Cursor.Digest != e.digest {
		return transcript.Session{}, ErrMoved
	}
	return doc, nil
}

func ReadFile(ctx context.Context, provider, project, path string) (transcript.Session, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return transcript.Session{}, err
	}
	defer root.Close()
	return (Store{Provider: provider}).read(ctx, root, filepath.Base(path), project)
}
