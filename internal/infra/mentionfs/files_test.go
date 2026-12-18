package mentionfs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/mention"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestReadSelectedText(t *testing.T) {
	dir := t.TempDir()
	check(t, os.MkdirAll(filepath.Join(dir, "src/sub"), 0700))
	file := filepath.Join(dir, "src/sub/first note")
	check(t, os.WriteFile(file, []byte("A\r\nB\nC"), 0600))
	reader := Reader{}
	var draft mention.Batch
	for _, name := range []string{"src/sub/first note#L2-L3 -- 読む", "src/sub", "src/sub/first note", "."} {
		next, e := draft.Attach(t.Context(), reader, dir, name)
		check(t, e)
		draft = next
	}
	check(t, os.WriteFile(file, []byte("after"), 0600))
	items := draft.Items()
	if len(items) != 4 || items[0].Text != "B\nC" || items[0].Comment != "読む" || items[1].Text != "" || !items[1].Folder || items[2].Text != "A\r\nB\nC" || !items[3].Folder {
		t.Fatal(items)
	}
	for name, want := range map[string]error{"src#L3": mention.ErrLines, "src/sub/first note#L9": mention.ErrLines, "missing": os.ErrNotExist, "src/sub/first note/tail": errType} {
		next, err := draft.Attach(t.Context(), reader, dir, name)
		if !errors.Is(err, want) || next != draft {
			t.Fatal(name, err)
		}
	}
}

func TestOrdinaryFilesOnly(t *testing.T) {
	dir := t.TempDir()
	inner := filepath.Join(dir, "inner")
	check(t, os.Mkdir(inner, 0700))
	check(t, os.WriteFile(filepath.Join(inner, "data"), []byte("secret"), 0600))
	check(t, os.Symlink("inner/data", filepath.Join(dir, "link")))
	check(t, os.Symlink("inner", filepath.Join(dir, "back")))
	check(t, os.Symlink(t.TempDir(), filepath.Join(dir, "outside")))
	check(t, syscall.Mkfifo(filepath.Join(dir, "pipe"), 0600))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, tc := range []struct {
		ctx       context.Context
		dir, path string
		want      error
	}{
		{ctx, dir, "inner/data", context.Canceled},
		{t.Context(), dir, "link", errType},
		{t.Context(), dir, "outside", errType},
		{t.Context(), dir, "back/data", errType},
		{t.Context(), dir, "pipe", errType},
		{t.Context(), dir, "../file", mention.ErrPath},
		{t.Context(), dir, ".git/config", mention.ErrPath},
		{t.Context(), "relative", "file", mention.ErrDirectory},
		{t.Context(), filepath.Join(dir, "missing"), "file", os.ErrNotExist},
	} {
		got, folder, err := (Reader{}).Read(tc.ctx, tc.dir, mention.Location{Path: tc.path})
		if got != "" || folder || !errors.Is(err, tc.want) {
			t.Fatal(tc.path, got, folder, err)
		}
	}
}

func TestLargeFilesCanBeNarrowed(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "input")
	check(t, os.WriteFile(target, []byte(strings.Repeat("a", 65000)+"\ntarget"), 0600))
	v, err := (mention.Batch{}).Attach(t.Context(), Reader{}, dir, "input#L2")
	if err != nil || v.Items()[0].Text != "target" {
		t.Fatal(v, err)
	}
	if _, err := v.Attach(t.Context(), Reader{}, dir, "input"); err != mention.ErrSize {
		t.Fatal(err)
	}
	check(t, os.Truncate(target, (2<<30)+1))
	if _, err := v.Attach(t.Context(), Reader{}, dir, "input#L1"); err != mention.ErrSize {
		t.Fatal(err)
	}
}

func TestReplacedEntries(t *testing.T) {
	dir := t.TempDir()
	check(t, os.Mkdir(filepath.Join(dir, "child"), 0700))
	check(t, os.WriteFile(filepath.Join(dir, "a"), []byte("a"), 0600))
	check(t, os.WriteFile(filepath.Join(dir, "b"), []byte("b"), 0600))
	root, err := os.OpenRoot(dir)
	check(t, err)
	defer root.Close()
	before, err := root.Lstat("a")
	check(t, err)
	if next, err := openChild(root, "child", before); next != nil || err != errChanged {
		t.Fatal(next, err)
	}
	if next, err := openChild(root, "gone", before); next != nil || !errors.Is(err, os.ErrNotExist) {
		t.Fatal(next, err)
	}
	for name, want := range map[string]error{"b": errChanged, "gone": os.ErrNotExist} {
		got, _, err := readEntry(t.Context(), root, name, before, mention.Location{Path: name})
		if !errors.Is(err, want) || got != "" {
			t.Fatal(got, err)
		}
	}
	a, err := root.Open("a")
	check(t, err)
	defer a.Close()
	check(t, os.Truncate(filepath.Join(dir, "a"), 0))
	if unchanged(a, before) {
		t.Fatal("missed truncate")
	}
}
