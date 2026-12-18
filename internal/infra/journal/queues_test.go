package journal

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/queue"
)

func TestQueueSnapshotAndAtomicTransfer(t *testing.T) {
	dir := testHome(t)
	db, peer := openTest(t, dir), openTest(t, dir)
	ctx := t.Context()
	item := domain.Submission{Key: "request", Thread: "thread", Text: "body-only-once", IncludeMemory: true, Model: "next"}
	receipt := domain.Receipt{Key: item.Key, Thread: item.Thread, Fingerprint: "hash"}
	e := domain.Effect{Thread: item.Thread, Key: item.Key}

	assert := func(d *DB, r tx.ReadOnlyTx, want string, owner string) {
		t.Helper()
		state, err := d.Queue(ctx, r, item.Thread)
		if err != nil || state.Owner != owner {
			t.Fatal(state, err)
		}
		got, ok, err := d.Queued(ctx, r, item.Key)
		if err != nil || ok != (want == "queued") {
			t.Fatal(got, ok, err)
		}
		if ok {
			if got != item || !slices.Equal(state.Keys, []string{item.Key}) {
				t.Fatal(got, state)
			}
			state.Keys[0] = "altered"
		} else if len(state.Keys) != 0 {
			t.Fatal(state)
		}
		rec, seen, err := d.Receipt(ctx, r, item.Key)
		if err != nil || seen != (want == "admitted") || seen && rec != receipt {
			t.Fatal(rec, seen, err)
		}
	}
	check := func(d *DB, want string, owner string) {
		t.Helper()
		if err := d.RunReadOnly(ctx, func(r tx.ReadOnlyTx) error {
			assert(d, r, want, owner)
			assert(d, r, want, owner)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	check(peer, "empty", "")
	if err := db.RunWritable(ctx, func(w tx.WritableTx) error {
		if db.SaveQueue(ctx, w, "", queue.State{}) == nil {
			t.Fatal("empty thread")
		}
		for _, bad := range []domain.Submission{{}, {Thread: "x"}, {Key: "x"}, {Thread: "x", Key: "k", Project: "/p"}} {
			if db.SaveQueued(ctx, w, bad) == nil {
				t.Fatal(bad)
			}
		}
		if err := db.SaveQueued(ctx, w, item); err != nil {
			return err
		}
		state, _ := (queue.State{}).Add(item.Key, "server")
		if err := db.SaveQueue(ctx, w, item.Thread, state); err != nil {
			return err
		}
		state.Keys[0] = "altered"
		assert(db, w, "queued", "server")
		other := item
		other.Thread = "other"
		if db.SaveQueued(ctx, w, other) != domain.ErrConflict ||
			db.InsertReceipt(ctx, w, receipt) != domain.ErrConflict ||
			db.RemoveQueued(ctx, w, domain.Effect{Thread: "other", Key: item.Key}) != queue.ErrMissing {
			t.Fatal("stole another thread's key")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	check(peer, "queued", "server")
	if err := peer.RunWritable(ctx, func(w tx.WritableTx) error {
		return peer.SaveQueue(ctx, w, item.Thread, queue.State{Keys: []string{item.Key}})
	}); err != nil {
		t.Fatal(err)
	}
	check(db, "queued", "")
	transfer := func(w tx.WritableTx) error {
		if err := db.RemoveQueued(ctx, w, e); err != nil {
			return err
		}
		if err := db.SaveQueue(ctx, w, item.Thread, queue.State{}); err != nil {
			return err
		}
		if err := db.InsertReceipt(ctx, w, receipt); err != nil {
			return err
		}
		if db.SaveQueued(ctx, w, item) != domain.ErrConflict || db.RemoveQueued(ctx, w, e) != queue.ErrMissing {
			t.Fatal("reused an admitted request")
		}
		assert(db, w, "admitted", "")
		return nil
	}
	if err := db.RunWritable(ctx, func(w tx.WritableTx) error {
		if err := transfer(w); err != nil {
			return err
		}
		return errDevice
	}); !errors.Is(err, errDevice) {
		t.Fatal(err)
	}
	check(peer, "queued", "")
	if err := db.RunWritable(ctx, transfer); err != nil {
		t.Fatal(err)
	}
	check(peer, "admitted", "")
	check(openTest(t, dir), "admitted", "")
	data, err := os.ReadFile(filepath.Join(dir, filename))
	if err != nil || strings.Count(string(data), item.Text) != 1 {
		t.Fatal("queue metadata rewrote the prompt", err)
	}
}
