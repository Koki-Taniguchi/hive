package journal

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
)

var errDevice = errors.New("device unavailable")

type faultFile struct {
	fileIO
	stage string
}

func (f faultFile) Stat() (os.FileInfo, error) {
	if f.stage == "stat" {
		return nil, errDevice
	}
	return f.fileIO.Stat()
}
func (f faultFile) ReadAt(p []byte, at int64) (int, error) {
	if f.stage == "read" {
		return 0, errDevice
	}
	return f.fileIO.ReadAt(p, at)
}
func (f faultFile) Truncate(at int64) error {
	if f.stage == "truncate" {
		return errDevice
	}
	return f.fileIO.Truncate(at)
}
func TestRefreshErrorsNeverOpenWriteView(t *testing.T) {
	db := openTest(t, testHome(t))
	if _, err := db.file.WriteString("torn"); err != nil {
		t.Fatal(err)
	}
	fail := func(tx.WritableTx) error { t.Fatal("transaction opened"); return nil }
	for _, fault := range []string{"stat", "read", "truncate"} {
		db.io = faultFile{db.file, fault}
		if err := db.RunWritable(t.Context(), fail); !errors.Is(err, errDevice) {
			t.Fatal(fault, err)
		}
	}
	db.io = db.file
	if err := db.RunWritable(t.Context(), func(w tx.WritableTx) error { return writeSet(t.Context(), db, w, "a") }); err != nil {
		t.Fatal(err)
	}
	if err := db.file.Truncate(0); err != nil {
		t.Fatal(err)
	}
	if err := db.RunWritable(t.Context(), fail); !errors.Is(err, ErrCorrupt) {
		t.Fatal(err)
	}
}
func TestLockCancellationAndClosedHandle(t *testing.T) {
	dir := testHome(t)
	a, b := openTest(t, dir), openTest(t, dir)
	if _, _, err := a.TryThreadLock(t.Context(), ""); err == nil {
		t.Fatal("empty identity")
	}
	if ok, err := lock(t.Context(), a.file, syscall.LOCK_EX, false); err != nil || !ok {
		t.Fatal(ok, err)
	}
	defer syscall.Flock(int(a.file.Fd()), syscall.LOCK_UN)
	fail := func(tx.ReadOnlyTx) error { t.Fatal("read without lock"); return nil }
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Millisecond)
	defer cancel()
	if err := b.RunReadOnly(ctx, fail); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if _, _, err := b.TryThreadLock(ctx, "id"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	b.gate <- struct{}{}
	if err := b.RunReadOnly(ctx, fail); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	<-b.gate
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if err := b.RunReadOnly(t.Context(), fail); !errors.Is(err, os.ErrClosed) {
		t.Fatal(err)
	}
}
func TestPrivateFileAndLockDirectory(t *testing.T) {
	dir := testHome(t)
	filenameInHome := filepath.Join(dir, filename)
	if err := os.WriteFile(filenameInHome, []byte("not private"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filenameInHome, 0644); err != nil {
		t.Fatal(err)
	}
	if db, err := Open(dir); err == nil {
		db.Close()
		t.Fatal("public journal accepted")
	}
	if err := privateDir(filenameInHome); err == nil {
		t.Fatal("regular file as directory")
	}
	if err := os.Chmod(filenameInHome, 0600); err != nil {
		t.Fatal(err)
	}
	locks := filepath.Join(dir, "locks")
	if err := os.Chmod(locks, 0755); err != nil {
		t.Fatal(err)
	}
	if db, err := Open(dir); err == nil {
		db.Close()
		t.Fatal("public lock directory accepted")
	}
	if err := os.Chmod(locks, 0700); err != nil {
		t.Fatal(err)
	}
	db := openTest(t, dir)
	if err := os.Rename(locks, filepath.Join(dir, "moved")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.TryThreadLock(t.Context(), "a"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

func TestUnencodableEventRetainsPreviousCommit(t *testing.T) {
	dir := testHome(t)
	db := openTest(t, dir)
	ctx := t.Context()
	if err := db.RunWritable(ctx, func(w tx.WritableTx) error { return writeSet(ctx, db, w, "a") }); err != nil {
		t.Fatal(err)
	}
	err := db.RunWritable(ctx, func(w tx.WritableTx) error {
		v := domain.Thread{ID: "a", Project: "bad", Updated: time.Date(11000, 1, 1, 0, 0, 0, 0, time.UTC)}
		return db.SaveThread(ctx, w, v)
	})
	if err == nil {
		t.Fatal("invalid timestamp committed")
	}
	checkView(t, db, "a", true)
	checkView(t, openTest(t, dir), "a", true)
}
func TestCompareTurnHonorsEpochAndPosition(t *testing.T) {
	var before, after domain.Turn
	before.Key = "z"
	after.Key = "a"
	before.At.Head = 7
	after.At.Head = 8
	if compareTurn(before, after) >= 0 {
		t.Fatal("turn key won over head")
	}
	before.At.Epoch = 1
	after.At.Epoch = 0
	if compareTurn(before, after) <= 0 {
		t.Fatal("turn head won over epoch")
	}
}
