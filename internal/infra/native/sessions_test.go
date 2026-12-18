package native

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/transcript"
)

func TestEnvironmentPaths(t *testing.T) {
	env := map[string]string{"HOME": "/u"}
	lookup := func(k string) string { return env[k] }
	check := func(p, path string) {
		t.Helper()
		s, err := For(p, lookup)
		if err != nil || s.Provider != p || s.Dir != path {
			t.Fatal(s, err)
		}
	}
	check("codex", "/u/.codex/sessions")
	check("pi", "/u/.pi/agent/sessions")
	check("claude", "/u/.claude/projects")
	env["CODEX_HOME"] = "/codex"
	env["CLAUDE_CONFIG_DIR"] = "/cc"
	env["PI_CODING_AGENT_DIR"] = "/pi"
	check("codex", "/codex/sessions")
	check("claude", "/cc/projects")
	check("pi", "/pi/sessions")
	env["PI_CODING_AGENT_SESSION_DIR"] = "/logs"
	check("pi", "/logs")
	env["CODEX_HOME"] = "relative"
	if _, err := For("codex", lookup); err == nil {
		t.Fatal("relative data root")
	}
	if _, err := For("agy", lookup); !errors.Is(err, transcript.ErrProvider) {
		t.Fatal(err)
	}
}

func put(t *testing.T, dir, name, text string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func logText(id, project, body string, at time.Time) string {
	return fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q,"cwd":%q}}
{"type":"event_msg","timestamp":%q,"payload":{"type":"user_message","message":%q}}
`, id, project, at.Format(time.RFC3339), body)
}

func TestLocalPreviewAndChangeDetection(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(1750000000, 0).UTC()
	project := t.TempDir()
	if err := os.Mkdir(filepath.Join(project, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	s := Store{Provider: "codex", Dir: t.TempDir()}
	put(t, s.Dir, "err.jsonl", "broken")
	put(t, s.Dir, "unrelated.jsonl", logText("other", "/other", "sensitive", now))
	put(t, s.Dir, "2025/06/15/sub/hidden.jsonl", logText("gone", project, "hidden", now))
	raw := logText("private-id", project, "text", now)
	p := put(t, s.Dir, "2025/06/15/native.jsonl", raw)
	put(t, s.Dir, "a.jsonl", logText("native2", project, "two", now.Add(-30*24*time.Hour)))
	put(t, s.Dir, "b.jsonl", logText("native3", project, "three", now.Add(-31*24*time.Hour)))
	put(t, s.Dir, "c.jsonl", logText("native4", project, "four", now.Add(-31*24*time.Hour)))
	for _, n := range []string{"1", "2"} {
		put(t, s.Dir, "dup"+n+".jsonl", logText("dup", project, "dupe", now))
	}
	link := filepath.Join(s.Dir, "link.jsonl")
	if err := os.Symlink(p, link); err != nil {
		t.Fatal(err)
	}
	v, err := s.List(ctx, project, now)
	if err != nil || len(v.Entries) != 4 || v.Skipped != 3 {
		t.Fatal(v, err)
	}
	b, _ := json.Marshal(v)
	for _, bad := range []string{"sensitive", "private-id", "native.jsonl", "dup", "hidden"} {
		if strings.Contains(string(b), bad) {
			t.Fatal(bad, string(b))
		}
	}
	if !v.Entries[0].Recent || !v.Entries[1].Recent || v.Entries[2].Recent || v.Entries[2].ID >= v.Entries[3].ID {
		t.Fatal(v)
	}
	first := v.Entries[0]
	doc, err := s.Load(ctx, project, first)
	if err != nil || doc.Opening() != "text" || doc.Key(project) != first.ID || first.Title != "text" || first.Messages != 1 {
		t.Fatal(doc, err)
	}
	put(t, s.Dir, first.file, strings.Replace(raw, "text", "same", 1))
	if _, err := s.Load(ctx, project, first); !errors.Is(err, ErrMoved) {
		t.Fatal("same size edit", err)
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Load(ctx, project, first); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if _, err := ReadFile(ctx, "codex", project, link); !errors.Is(err, ErrUnsafe) {
		t.Fatal(err)
	}
}

func TestExplicitFileAndFailures(t *testing.T) {
	ctx := t.Context()
	now := time.Now()
	project := t.TempDir()
	s := Store{Provider: "codex", Dir: filepath.Join(t.TempDir(), "empty")}
	if v, err := s.List(ctx, project, now); err != nil || len(v.Entries) > 0 {
		t.Fatal(v, err)
	}
	if _, err := s.Load(ctx, project, Entry{}); err == nil {
		t.Fatal("missing root")
	}
	if _, err := ReadFile(ctx, "codex", project, filepath.Join(s.Dir, "a.jsonl")); err == nil {
		t.Fatal("missing parent")
	}
	file := put(t, s.Dir, "a.jsonl", logText("id", project, "hello", now))
	if doc, err := ReadFile(ctx, "codex", project, file); err != nil || doc.Opening() != "hello" {
		t.Fatal(doc, err)
	}
	for _, p := range []string{file + ".txt", filepath.Join(s.Dir, "pipe.jsonl")} {
		if strings.HasSuffix(p, "pipe.jsonl") {
			if err := syscall.Mkfifo(p, 0600); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := ReadFile(ctx, "codex", project, p); !errors.Is(err, ErrUnsafe) {
			t.Fatal(p, err)
		}
	}
	if _, err := ReadFile(ctx, "codex", "/other", file); !errors.Is(err, transcript.ErrOtherProject) {
		t.Fatal(err)
	}
	if _, err := (Store{Dir: file}).List(ctx, project, now); err == nil {
		t.Fatal("file as root")
	}
	done, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.List(done, project, now); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
func TestClaudeSkipsChildSessions(t *testing.T) {
	s := Store{Provider: "claude", Dir: t.TempDir()}
	for i, name := range []string{"cwd/agent-tool.jsonl", "cwd/parent/subagents/child.jsonl", "cwd/main.jsonl", "cwd/.tmp.jsonl"} {
		put(t, s.Dir, name, fmt.Sprintf(`{"type":"user","sessionId":"u%d","cwd":"/p","message":{"role":"user","content":"hello"}}`, i))
	}
	if v, err := s.List(t.Context(), "/p", time.Now()); err != nil || len(v.Entries) != 1 || v.Entries[0].file != "cwd/main.jsonl" {
		t.Fatal(v, err)
	}
}

type changedRoot struct {
	*os.Root
	tooLarge bool
	open     func() (*os.File, error)
}
type largeInfo struct{ fs.FileInfo }

func (largeInfo) Size() int64 { return transcript.MaxFile + 1 }
func (r changedRoot) Lstat(n string) (fs.FileInfo, error) {
	st, err := r.Root.Lstat(n)
	if r.tooLarge {
		return largeInfo{st}, err
	}
	return st, err
}
func (r changedRoot) OpenFile(_ string, _ int, _ fs.FileMode) (*os.File, error) { return r.open() }
func TestFileChangesBeforeOpen(t *testing.T) {
	s := Store{Provider: "codex", Dir: t.TempDir()}
	put(t, s.Dir, "a.jsonl", "one")
	b := put(t, s.Dir, "b.jsonl", "two")
	root, err := os.OpenRoot(s.Dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for _, v := range []struct {
		change changedRoot
		want   error
	}{
		{changedRoot{Root: root, tooLarge: true}, transcript.ErrSize},
		{changedRoot{Root: root, open: func() (*os.File, error) { return nil, fs.ErrPermission }}, fs.ErrPermission},
		{changedRoot{Root: root, open: func() (*os.File, error) { return os.Open(b) }}, ErrMoved},
	} {
		if _, err := s.read(t.Context(), v.change, "a.jsonl", "/project"); !errors.Is(err, v.want) {
			t.Fatal(v, err)
		}
	}
}

func TestOversizedSerializedConversationSkipped(t *testing.T) {
	s := Store{Provider: "codex", Dir: t.TempDir()}
	put(t, s.Dir, "large.jsonl", logText("id", "/p", strings.Repeat("<", 1<<20), time.Now()))
	if v, err := s.List(t.Context(), "/p", time.Now()); err != nil || v.Skipped != 1 || len(v.Entries) > 0 {
		t.Fatal(v, err)
	}
}
