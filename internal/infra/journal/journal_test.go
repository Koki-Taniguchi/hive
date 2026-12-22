package journal

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

func testHome(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "hive")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func openTest(t *testing.T, dir string) *DB {
	t.Helper()
	db, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func writeSet(ctx context.Context, db *DB, w tx.WritableTx, id string) error {
	thread := domain.Thread{ID: id, Project: "/somewhere", Epoch: 1, Head: 2}
	at := thread.Anchor(policy.Target{Provider: "a"}, 0)
	n := int64(42)
	if err := db.SaveThread(ctx, w, thread); err != nil {
		return err
	}
	if err := db.InsertReceipt(ctx, w, domain.Receipt{Key: id, Fingerprint: "record", Thread: id}); err != nil {
		return err
	}
	if err := db.SaveTurn(ctx, w, domain.Turn{Key: id, At: at, Prompt: "hello", Status: domain.Running, Reply: agent.Result{Usage: agent.Usage{Tokens: &n}}}); err != nil {
		return err
	}
	if err := db.SaveSession(ctx, w, policy.Session{ID: "session", At: at}); err != nil {
		return err
	}
	if err := db.SaveMemory(ctx, w, domain.Memory{Project: id, Revision: 1, Notes: map[string]string{"n": "init"}}); err != nil {
		return err
	}
	return db.Reserve(ctx, w, domain.Effect{Thread: id, Key: id})
}

func assertSet(t *testing.T, db *DB, r tx.ReadOnlyTx, id string, want bool) {
	t.Helper()
	ctx := t.Context()
	thr, ok, err := db.Thread(ctx, r, id)
	if err != nil || ok != want || (want && thr.Project != "/somewhere") {
		t.Fatal("thread", err, thr)
	}
	rec, ok, err := db.Receipt(ctx, r, id)
	if err != nil || ok != want || (want && rec.Thread != id) {
		t.Fatal("receipt", err, rec)
	}
	turn, ok, err := db.Turn(ctx, r, id)
	if err != nil || ok != want || (want && (turn.Prompt != "hello" || *turn.Reply.Usage.Tokens != 42)) {
		t.Fatal("turn", turn, err)
	}
	h, err := db.History(ctx, r, id)
	if err != nil || (len(h) > 0) != want || (want && (len(h) != 1 || h[0].Key != id)) {
		t.Fatal("history", h, err)
	}
	m, err := db.Memory(ctx, r, id)
	if err != nil || (m.Notes["n"] == "init") != want {
		t.Fatal("memory", m, err)
	}
	s, err := db.Session(ctx, r, id, policy.Target{Provider: "a"})
	if err != nil || (s.ID == "session") != want {
		t.Fatal("session", s, err)
	}
	e, ok, err := db.FindEffect(ctx, r, id)
	if err != nil || ok != want || (want && e.Key != id) {
		t.Fatal("effect", err, e)
	}
	if want {
		m.Notes["n"] = "changed"
		*turn.Reply.Usage.Tokens = 12
	}
}

func checkView(t *testing.T, db *DB, id string, want bool) {
	t.Helper()
	if err := db.RunReadOnly(t.Context(), func(r tx.ReadOnlyTx) error {
		if _, ok := r.(tx.WritableTx); ok {
			t.Fatal("read transaction can write")
		}
		assertSet(t, db, r, id, want)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAtomicAcrossRepositories(t *testing.T) {
	dir := testHome(t)
	a, b := openTest(t, dir), openTest(t, dir)
	ctx := t.Context()
	stop := errors.New("rollback")
	var expired tx.WritableTx
	err := a.RunWritable(ctx, func(w tx.WritableTx) error {
		expired = w
		if err := writeSet(ctx, a, w, "a"); err != nil {
			t.Fatal(err)
		}
		assertSet(t, a, w, "a", true)
		if _, _, err := b.Thread(ctx, w, "a"); !errors.Is(err, ErrForeignTx) {
			t.Fatal(err)
		}
		return stop
	})
	if !errors.Is(err, stop) {
		t.Fatal(err)
	}
	if err := a.SaveThread(ctx, expired, domain.Thread{ID: "a", Project: "p"}); !errors.Is(err, ErrForeignTx) {
		t.Fatal(err)
	}
	checkView(t, a, "a", false)
	checkView(t, b, "a", false)
	if err := a.RunWritable(ctx, func(w tx.WritableTx) error { return writeSet(ctx, a, w, "a") }); err != nil {
		t.Fatal(err)
	}
	checkView(t, a, "a", true)
	checkView(t, b, "a", true)
	checkView(t, a, "a", true)
	data, err := os.ReadFile(filepath.Join(dir, filename))
	if err != nil || bytes.Count(data, []byte("\n")) != 1 || !json.Valid(data) {
		t.Fatalf("expected one JSON transaction: %v", err)
	}
	err = b.RunWritable(ctx, func(w tx.WritableTx) error {
		return b.InsertReceipt(ctx, w, domain.Receipt{Key: "a", Fingerprint: "again"})
	})
	if !errors.Is(err, domain.ErrDuplicate) {
		t.Fatal(err)
	}
	err = b.RunWritable(ctx, func(w tx.WritableTx) error { return b.Retire(ctx, w, domain.Effect{Thread: "a", Key: "b"}) })
	if !errors.Is(err, domain.ErrStale) {
		t.Fatal(err)
	}
	checkView(t, openTest(t, dir), "a", true)
}

func TestCancelAndPanicRollback(t *testing.T) {
	db := openTest(t, testHome(t))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := db.RunWritable(ctx, func(w tx.WritableTx) error {
		if err := writeSet(ctx, db, w, "a"); err != nil {
			return err
		}
		cancel()
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	func() {
		defer func() {
			if recover() != "panic" {
				t.Fatal("expected panic")
			}
		}()
		db.RunWritable(t.Context(), func(w tx.WritableTx) error {
			if err := writeSet(t.Context(), db, w, "a"); err != nil {
				t.Fatal(err)
			}
			panic("panic")
		})
	}()
	checkView(t, db, "a", false)
}

type badIO struct {
	fileIO
	fault  string
	failed bool
}

func (b *badIO) WriteAt(p []byte, n int64) (int, error) {
	if b.fault == "short" {
		return b.fileIO.WriteAt(p[:len(p)/2], n)
	}
	return b.fileIO.WriteAt(p, n)
}
func (b *badIO) Sync() error {
	if b.fault == "always" || (b.fault == "once" && !b.failed) {
		b.failed = true
		return io.ErrUnexpectedEOF
	}
	return b.fileIO.Sync()
}

func TestNoCommitOnDiskFailure(t *testing.T) {
	for _, fault := range []string{"short", "once", "always"} {
		t.Run(fault, func(t *testing.T) {
			dir := testHome(t)
			db := openTest(t, dir)
			db.io = &badIO{fileIO: db.io, fault: fault}
			err := db.RunWritable(t.Context(), func(w tx.WritableTx) error { return writeSet(t.Context(), db, w, "abc") })
			if err == nil || (db.poison != nil) != (fault == "always") {
				t.Fatalf("fault=%s err=%v poison=%v", fault, err, db.poison)
			}
			checkView(t, openTest(t, dir), "abc", false)
		})
	}
}

func TestDamagedTailAndCorruption(t *testing.T) {
	dir := testHome(t)
	db := openTest(t, dir)
	commit := func(id string) {
		t.Helper()
		if err := db.RunWritable(t.Context(), func(w tx.WritableTx) error { return writeSet(t.Context(), db, w, id) }); err != nil {
			t.Fatal(err)
		}
	}
	commit("a")
	if _, err := db.file.WriteAt([]byte("{missing"), db.offset); err != nil {
		t.Fatal(err)
	}
	checkView(t, db, "a", true)
	commit("b")
	checkView(t, openTest(t, dir), "b", true)
	if _, err := db.file.WriteAt([]byte("X"), 1); err != nil {
		t.Fatal(err)
	}
	other := openTest(t, dir)
	err := other.RunWritable(t.Context(), func(tx.WritableTx) error { t.Fatal("transaction opened on corrupt log"); return nil })
	if !errors.Is(err, ErrCorrupt) {
		t.Fatal(err)
	}
}

func TestConcurrentHandles(t *testing.T) {
	dir := testHome(t)
	a, b := openTest(t, dir), openTest(t, dir)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	release, ok, err := a.TryThreadLock(ctx, "thread")
	if err != nil || !ok {
		t.Fatal(err)
	}
	defer release()
	if _, ok, err := b.TryThreadLock(ctx, "thread"); ok || err != nil {
		t.Fatal("same thread lock", err, ok)
	}
	other, ok, err := b.TryThreadLock(ctx, "thread2")
	if err != nil || !ok {
		t.Fatal(err)
	}
	other()
	release()
	release()
	reopen, ok, err := b.TryThreadLock(ctx, "thread")
	if err != nil || !ok {
		t.Fatal(err)
	}
	reopen()

	var group sync.WaitGroup
	for i := range 12 {
		group.Go(func() {
			db := []*DB{a, b}[i%2]
			err := db.RunWritable(ctx, func(w tx.WritableTx) error { return writeSet(ctx, db, w, fmt.Sprint(i)) })
			if err != nil {
				t.Error(err)
			}
		})
	}
	group.Wait()
	checkView(t, a, "11", true)
	checkView(t, b, "0", true)
	checkView(t, openTest(t, dir), "7", true)
}

func TestRejectSharedAndUnsafePaths(t *testing.T) {
	dir := testHome(t)
	path := filepath.Join(dir, "shared")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0755); err != nil {
		t.Fatal(err)
	}
	if db, err := Open(path); err == nil {
		db.Close()
		t.Fatal("accepted public directory")
	}
	if err := os.Symlink("unrelated", filepath.Join(dir, filename)); err != nil {
		t.Fatal(err)
	}
	if db, err := Open(dir); err == nil {
		db.Close()
		t.Fatal("followed symlink")
	}
	if db, err := Open("relative"); err == nil {
		db.Close()
		t.Fatal("accepted relative directory")
	}
}

func TestLargeRecords(t *testing.T) {
	dir := testHome(t)
	db := openTest(t, dir)
	text := strings.Repeat("あ", 120000)
	if err := db.RunWritable(t.Context(), func(w tx.WritableTx) error {
		return db.SaveTurn(t.Context(), w, domain.Turn{Key: "a", At: policy.Anchor{Thread: "th"}, Prompt: text})
	}); err != nil {
		t.Fatal(err)
	}
	b := openTest(t, dir)
	if err := b.RunReadOnly(t.Context(), func(r tx.ReadOnlyTx) error {
		x, ok, err := b.Turn(t.Context(), r, "a")
		if !ok || x.Prompt != text {
			t.Fatal("short large message")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestTurnActivityScriptsAndThoughtsRoundTrip(t *testing.T) {
	dir := testHome(t)
	db := openTest(t, dir)
	want := activity.Log{
		Items: []activity.Item{
			{Number: 1, Kind: activity.Command, State: activity.Completed, ExitCode: new(0)},
			{Number: 2, Kind: activity.Read, State: activity.Completed},
		},
		Headings: map[int]activity.Heading{
			1: {Tool: "Bash", Subject: "git diff"},
			2: {Subject: "main.go"},
		},
		Scripts: map[int]string{
			1: "set -eu\ngit diff -- main.go\necho '<ok>'",
		},
		Thoughts: []activity.Thought{
			{After: 0, Text: "Inspecting diff\n"},
			{After: 1, Text: "Reading main.go next"},
		},
		Clipped: true,
	}
	turn := domain.Turn{
		Key:    "k1",
		At:     policy.Anchor{Thread: "th", Project: "/work"},
		Prompt: "check diff",
		Status: domain.Completed,
		Reply:  agent.Result{Text: "done", Activity: want.Clone()},
	}
	if err := db.RunWritable(t.Context(), func(w tx.WritableTx) error {
		return db.SaveTurn(t.Context(), w, turn)
	}); err != nil {
		t.Fatal(err)
	}
	// Mutating the caller's original Log must not affect stored state.
	turn.Reply.Activity.Scripts[1] = "mutated"
	turn.Reply.Activity.Thoughts[0].Text = "mutated"

	reopened := openTest(t, dir)
	if err := reopened.RunReadOnly(t.Context(), func(r tx.ReadOnlyTx) error {
		got, ok, err := reopened.Turn(t.Context(), r, "k1")
		if err != nil || !ok {
			t.Fatalf("Turn: ok=%v err=%v", ok, err)
		}
		wantJSON, _ := json.Marshal(want)
		gotJSON, _ := json.Marshal(got.Reply.Activity)
		if string(gotJSON) != string(wantJSON) {
			t.Fatalf("round-trip mismatch:\ngot:  %s\nwant: %s", gotJSON, wantJSON)
		}
		// Mutating the returned copy must not affect subsequent reads.
		got.Reply.Activity.Scripts[1] = "changed"
		got.Reply.Activity.Thoughts[0].Text = "changed"
		hist, err := reopened.History(t.Context(), r, "th")
		if err != nil || len(hist) != 1 {
			t.Fatalf("History: len=%d err=%v", len(hist), err)
		}
		histJSON, _ := json.Marshal(hist[0].Reply.Activity)
		if string(histJSON) != string(wantJSON) {
			t.Fatalf("history mutated:\ngot:  %s\nwant: %s", histJSON, wantJSON)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
