package private

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type entry struct {
	Value int `json:"value"`
}

func testStore(t *testing.T) Store { return Store{Dir: filepath.Join(t.TempDir(), "private")} }

func TestLockedAcrossWriters(t *testing.T) {
	s := testStore(t)
	const name = "mcp.json"
	ctx := t.Context()
	var workers sync.WaitGroup
	for range 10 {
		workers.Go(func() {
			if err := s.Locked(ctx, name, func(d Document) error {
				var v entry
				if err := d.Read(&v); err != nil && !errors.Is(err, fs.ErrNotExist) {
					return err
				}
				v.Value++
				return d.Write(v)
			}); err != nil {
				t.Error(err)
			}
		})
	}
	workers.Wait()
	var dst entry
	if err := s.Read(name, &dst); err != nil || dst.Value != 10 {
		t.Fatal(dst, err)
	}
	if st, err := os.Stat(filepath.Join(s.Dir, name)); err != nil || st.Mode().Perm() != 0600 {
		t.Fatal(st, err)
	}
	if err := s.Locked(ctx, name, func(d Document) error {
		stopped, cancel := context.WithCancel(ctx)
		cancel()
		if err := s.Locked(stopped, name, nil); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		short, stop := context.WithTimeout(ctx, 25*time.Millisecond)
		defer stop()
		if err := s.Locked(short, name, nil); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		if err := s.Locked(ctx, "other", func(doc Document) error { return doc.Write(dst) }); err != nil {
			t.Fatal(err)
		}
		if err := d.Remove(); err != nil {
			t.Fatal(err)
		}
		return d.Remove()
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Read(name, &dst); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
}

func TestTryLockHasOneHolder(t *testing.T) {
	s := testStore(t)
	release, err := s.TryLock("job")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.TryLock("job"); !errors.Is(err, ErrLocked) {
		t.Fatal(err)
	}
	other, err := s.TryLock("other")
	if err != nil {
		t.Fatal(err)
	}
	other()
	release()
	if left, err := os.ReadDir(s.Dir); err != nil || len(left) != 0 {
		t.Fatal(left, err)
	}
	if _, err := s.TryLock("../job"); !errors.Is(err, ErrUnsafe) {
		t.Fatal(err)
	}

	// release removes the file while others have it open.
	var holders, taken atomic.Int32
	var workers sync.WaitGroup
	for range 8 {
		workers.Go(func() {
			for range 200 {
				release, err := s.TryLock("job")
				if errors.Is(err, ErrLocked) {
					continue
				}
				if err != nil {
					t.Error(err)
					return
				}
				if holders.Add(1) != 1 {
					t.Error("two holders")
				}
				taken.Add(1)
				holders.Add(-1)
				release()
			}
		})
	}
	workers.Wait()
	if taken.Load() == 0 {
		t.Error("nobody got the lock")
	}
}

func TestReadersDoNotNoticeWriters(t *testing.T) {
	s := testStore(t)
	write := func(n int) error {
		return s.Locked(t.Context(), "doc.json", func(d Document) error { return d.Write(n) })
	}
	if err := write(0); err != nil {
		t.Fatal(err)
	}
	written := make(chan struct{})
	var readers sync.WaitGroup
	for range 4 {
		readers.Go(func() {
			for {
				select {
				case <-written:
					return
				default:
				}
				var n int
				if err := s.Read("doc.json", &n); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	for n := range 50 {
		if err := write(n); err != nil {
			t.Error(err)
		}
	}
	close(written)
	readers.Wait()
}

func TestInvalidDocumentsAndLinks(t *testing.T) {
	s := testStore(t)
	for _, name := range []string{"", ".", "..", "../x", "a/b", ".n"} {
		if err := s.Locked(t.Context(), name, nil); !errors.Is(err, ErrUnsafe) {
			t.Fatal(name, err)
		}
		if err := s.Read(name, nil); !errors.Is(err, ErrUnsafe) {
			t.Fatal(err)
		}
	}
	if err := (Store{Dir: "relative"}).Locked(t.Context(), "a", nil); !errors.Is(err, ErrUnsafe) {
		t.Fatal(err)
	}
	d, err := s.open("entry")
	if err != nil {
		t.Fatal(err)
	}
	defer d.root.Close()
	for _, raw := range []string{"null", "  null\n", "[]", "{", "{}{}", "{} xx", `{"unknown":"sensitive"}`, strings.Repeat(" ", limit+1)} {
		if err := d.root.WriteFile("entry", []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if err := d.Read(new(entry)); !errors.Is(err, ErrInvalid) {
			t.Fatal(err)
		}
	}
	for _, v := range []any{nil, make(chan int), strings.Repeat("x", limit)} {
		if err := d.Write(v); !errors.Is(err, ErrInvalid) {
			t.Fatal(err)
		}
	}
	if err = d.Write(entry{Value: 7}); err != nil {
		t.Fatal(err)
	}
	if err := d.root.Symlink("entry", "pointer"); err != nil {
		t.Fatal(err)
	}
	if err := s.Read("pointer", new(entry)); err == nil {
		t.Fatal("symbolic link")
	}
	if err := d.root.Link("entry", "other"); err != nil {
		t.Fatal(err)
	}
	if err := s.Read("other", new(entry)); !errors.Is(err, ErrUnsafe) {
		t.Fatal(err)
	}
	if err := d.root.Symlink("entry", ".entry.lock"); err != nil {
		t.Fatal(err)
	}
	if err := s.Locked(t.Context(), "entry", nil); err == nil {
		t.Fatal("symbolic lock")
	}
	if err := os.Chmod(s.Dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := s.Read("entry", nil); !errors.Is(err, ErrUnsafe) {
		t.Fatal(err)
	}
	if err := (Store{Dir: filepath.Join(s.Dir, "entry")}).Read("x", nil); err == nil {
		t.Fatal("file as directory")
	}
}

func TestDocumentIOFailures(t *testing.T) {
	closed, e := os.CreateTemp(t.TempDir(), "lock")
	if e != nil {
		t.Fatal(e)
	}
	closed.Close()
	if acquire(t.Context(), closed) == nil {
		t.Fatal("lock on a closed descriptor")
	}
	s := testStore(t)
	d, err := s.open("item")
	if err != nil {
		t.Fatal(err)
	}
	if err = d.root.Mkdir("item", 0700); err != nil {
		t.Fatal(err)
	}
	if err = d.Write(1); err == nil {
		t.Fatal("overwrote directory")
	}
	if err = d.root.Mkdir(".item.new", 0700); err != nil {
		t.Fatal(err)
	}
	if err = d.root.WriteFile(".item.new/file", nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err = d.Write(1); err == nil {
		t.Fatal("removed nonempty directory")
	}
	if err = d.root.Close(); err != nil {
		t.Fatal(err)
	}
	if d.Remove() == nil || d.sync() == nil {
		t.Fatal("closed document")
	}
}
