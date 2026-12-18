package journal

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/meter"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/queue"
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
		_, err = db.Quotas(ctx, w)
		check(err)
		check(db.SaveQuota(ctx, w, domain.QuotaSnapshot{}))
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
		_, err = db.Queue(ctx, w, "t")
		check(err)
		_, _, err = db.Queued(ctx, w, "k")
		check(err)
		check(db.SaveQueue(ctx, w, "t", queue.State{}))
		check(db.SaveQueued(ctx, w, domain.Submission{}))
		check(db.RemoveQueued(ctx, w, domain.Effect{}))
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
		usage := agent.Usage{Limit: &agent.StopLimit{Kind: agent.RateLimit, Windows: []agent.LimitWindow{{Name: "first", ResetsAt: &reset}}}, Breakdown: &meter.Tokens{Input: 7}, Tokens: &n, SessionTokens: &n, Context: &n, Capacity: &n, Limits: []agent.Quota{{Name: "q", ResetsAt: &reset}}}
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
		usage.Breakdown.Input = 99
		usage.Limits[0].Name = "bad"
		usage.Limit.Kind = agent.SpendLimit
		usage.Limit.Windows[0].Name = "bad"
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
		if u.Limit == nil || u.Limit.Kind != agent.RateLimit || u.Limit.Windows[0].Name != "first" || u.Limit.Windows[0].ResetsAt.Unix() != 600 {
			t.Fatal("aliased limit", u.Limit)
		}
		if u.Breakdown == nil || u.Breakdown.Input != 7 || *u.Tokens != 7 || *u.Context != 7 || *u.Capacity != 7 || *u.SessionTokens != 7 || u.Limits[0].Name != "q" || u.Limits[0].ResetsAt.Unix() != 600 {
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
func TestQuotaSnapshotIsolation(t *testing.T) {
	home := testHome(t)
	a := openTest(t, home)
	b := openTest(t, home)
	ctx := t.Context()
	now := time.Unix(77, 0).UTC()
	at := now
	ok := false
	n := int64(1)
	snapshot := domain.QuotaSnapshot{Provider: "codex", Profile: "profile", At: now, Value: agent.Allowance{Windows: []agent.Quota{{Name: "week", ResetsAt: &at}}, Allowed: &ok, Resets: &n}}
	check := func(db *DB, r tx.ReadOnlyTx) {
		t.Helper()
		got, err := db.Quotas(ctx, r)
		if err != nil || len(got) != 1 {
			t.Fatal(got, err)
		}
		x := got[0]
		v := x.Value
		if x.At != now || x.Profile != "profile" || x.Provider != "codex" || *v.Allowed || *v.Resets != 1 || v.Windows[0].Name != "week" || *v.Windows[0].ResetsAt != now {
			t.Fatal(x)
		}
		*v.Allowed = true
		*v.Resets = 5
		*v.Windows[0].ResetsAt = time.Time{}
		v.Windows[0].Name = "changed"
	}
	err := a.RunWritable(ctx, func(w tx.WritableTx) error {
		for _, bad := range []domain.QuotaSnapshot{{}, {Provider: "a", Profile: "p", At: now}, {Provider: "a\x00b", Profile: "c", At: now, Value: snapshot.Value}} {
			if a.SaveQuota(ctx, w, bad) == nil {
				t.Fatal("incomplete quota")
			}
		}
		if err := a.SaveQuota(ctx, w, snapshot); err != nil {
			return err
		}
		ok, n, at = true, 8, time.Time{}
		snapshot.Value.Windows[0].Name = "other"
		check(a, w)
		check(a, w)
		snapshot.At = now.Add(-time.Hour)
		return a.SaveQuota(ctx, w, snapshot)
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, db := range []*DB{a, b} {
		if err := db.RunReadOnly(ctx, func(r tx.ReadOnlyTx) error { check(db, r); check(db, r); return nil }); err != nil {
			t.Fatal(err)
		}
	}
}
