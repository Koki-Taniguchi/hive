package journal

import (
	"context"
	"errors"
	"testing"
	"time"

	"hive/internal/agent"
	"hive/internal/domain"
	"hive/internal/domain/tx"
	"hive/internal/policy"
)

func TestAllPortsRejectInvalidHandles(t *testing.T) {
	db := openTest(t, testHome(t))
	ctx := t.Context()
	verify := func(ctx context.Context, w tx.WritableTx, want error) {
		t.Helper()
		check := func(err error) {
			t.Helper()
			if !errors.Is(err, want) {
				t.Fatalf("got %v want %v", err, want)
			}
		}
		_, _, err := db.Thread(ctx, w, "t")
		check(err)
		_, err = db.Threads(ctx, w)
		check(err)
		check(db.SaveThread(ctx, w, domain.Thread{}))
		_, _, err = db.Turn(ctx, w, "t")
		check(err)
		_, err = db.History(ctx, w, "t")
		check(err)
		check(db.SaveTurn(ctx, w, domain.Turn{}))
		_, _, err = db.Receipt(ctx, w, "k")
		check(err)
		check(db.InsertReceipt(ctx, w, domain.Receipt{}))
		_, err = db.Session(ctx, w, "t", policy.Target{})
		check(err)
		check(db.SaveSession(ctx, w, policy.Session{}))
		_, err = db.Memory(ctx, w, "/x")
		check(err)
		check(db.SaveMemory(ctx, w, domain.Memory{}))
		_, err = db.Pending(ctx, w)
		check(err)
		_, _, err = db.FindEffect(ctx, w, "t")
		check(err)
		check(db.Reserve(ctx, w, domain.Effect{}))
		check(db.Retire(ctx, w, domain.Effect{}))
	}
	verify(ctx, tx.Writable{}, ErrForeignTx)
	var stale tx.WritableTx
	if err := db.RunWritable(ctx, func(w tx.WritableTx) error {
		stale = w
		ended, cancel := context.WithCancel(ctx)
		cancel()
		verify(ended, w, context.Canceled)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	verify(ctx, stale, ErrForeignTx)
}

func TestReadOwnWritesAndRejectInvalidValues(t *testing.T) {
	ctx := t.Context()
	db := openTest(t, testHome(t))
	err := db.RunWritable(ctx, func(w tx.WritableTx) error {
		if db.SaveThread(ctx, w, domain.Thread{ID: "missing-project"}) == nil ||
			db.SaveTurn(ctx, w, domain.Turn{Key: "missing-thread"}) == nil ||
			db.InsertReceipt(ctx, w, domain.Receipt{Key: "missing-hash"}) == nil ||
			db.SaveSession(ctx, w, policy.Session{ID: "missing-thread"}) == nil ||
			db.Reserve(ctx, w, domain.Effect{Key: "missing-thread"}) == nil {
			t.Fatal("accepted incomplete identity")
		}
		if err := db.SaveMemory(ctx, w, domain.Memory{Project: "/p", Revision: 2}); !errors.Is(err, domain.ErrStale) {
			t.Fatal(err)
		}
		a := domain.Thread{ID: "b", Project: "/p", Epoch: 1, Updated: time.Unix(2, 0)}
		b := domain.Thread{ID: "a", Project: "/p", Epoch: 1, Updated: time.Unix(2, 0)}
		c := domain.Thread{ID: "z", Project: "/p", Epoch: 1, Updated: time.Unix(3, 0)}
		for _, v := range []domain.Thread{a, c, b} {
			if err := db.SaveThread(ctx, w, v); err != nil {
				return err
			}
		}
		threads, err := db.Threads(ctx, w)
		if err != nil || len(threads) != 3 || threads[0] != c || threads[1] != b || threads[2] != a {
			t.Fatal(threads, err)
		}
		reservation := domain.Effect{Thread: "b", Key: "A"}
		if err := db.Reserve(ctx, w, reservation); err != nil {
			return err
		}
		p, err := db.Pending(ctx, w)
		if err != nil || len(p) != 1 || p[0] != reservation {
			t.Fatal(p, err)
		}
		if err := db.Reserve(ctx, w, reservation); !errors.Is(err, domain.ErrBusy) {
			t.Fatal(err)
		}
		if err := db.Retire(ctx, w, reservation); err != nil {
			return err
		}
		n := int64(7)
		reset := time.Unix(600, 0)
		usage := agent.Usage{Tokens: &n, SessionTokens: &n, Context: &n, Capacity: &n, Limits: []agent.Quota{{Name: "q", ResetsAt: &reset}}}
		for _, key := range []string{"Z", "A"} {
			turn := domain.Turn{Key: key, At: a.Anchor(policy.Target{}, 0), Reply: agent.Result{Usage: usage}, Status: domain.Completed}
			if err := db.SaveTurn(ctx, w, turn); err != nil {
				return err
			}
			if err := db.SaveTurn(ctx, w, turn); !errors.Is(err, domain.ErrStale) {
				t.Fatal(err)
			}
		}
		n = 0
		reset = time.Time{}
		usage.Limits[0].Name = "bad"
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	err = db.RunReadOnly(ctx, func(r tx.ReadOnlyTx) error {
		items, err := db.History(ctx, r, "b")
		if err != nil || len(items) != 2 || items[0].Key != "A" || items[1].Key != "Z" {
			t.Fatal(items, err)
		}
		u := items[0].Reply.Usage
		if *u.Tokens != 7 || *u.Context != 7 || *u.Capacity != 7 || *u.SessionTokens != 7 || u.Limits[0].Name != "q" || u.Limits[0].ResetsAt.Unix() != 600 {
			t.Fatal("aliased data", u)
		}
		p, err := db.Pending(ctx, r)
		if err != nil || len(p) != 0 {
			t.Fatal(p, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
