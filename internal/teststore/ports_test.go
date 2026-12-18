package teststore_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/queue"
	"github.com/Koki-Taniguchi/hive/internal/teststore"
)

func TestPortIdentityRequirements(t *testing.T) {
	d := teststore.New(t).Open(t)
	ctx := t.Context()
	must(t, d.RunWritable(ctx, func(w tx.WritableTx) error {
		for name, err := range map[string]error{
			"thread":  d.SaveThread(ctx, w, domain.Thread{}),
			"turn":    d.SaveTurn(ctx, w, domain.Turn{}),
			"session": d.SaveSession(ctx, w, policy.Session{}),
			"receipt": d.InsertReceipt(ctx, w, domain.Receipt{}),
			"effect":  d.Reserve(ctx, w, domain.Effect{}),
			"memory":  d.SaveMemory(ctx, w, domain.Memory{}),
			"quota":   d.SaveQuota(ctx, w, domain.QuotaSnapshot{}),
			"order":   d.SaveQueue(ctx, w, "", queue.State{}),
			"queued":  d.SaveQueued(ctx, w, domain.Submission{}),
		} {
			if err == nil {
				t.Error(name, "missing identity")
			}
		}
		return nil
	}))
}

func TestForeignTransactionsCannotMutateRows(t *testing.T) {
	f := teststore.New(t)
	d := f.Open(t)
	ctx := t.Context()
	must(t, f.Open(t).RunWritable(ctx, func(w tx.WritableTx) error {
		for name, err := range map[string]error{
			"turn":    d.SaveTurn(ctx, w, domain.Turn{Key: "r", At: policy.Anchor{Thread: "t"}}),
			"receipt": d.InsertReceipt(ctx, w, domain.Receipt{Key: "k", Fingerprint: "f"}),
			"effect":  d.Reserve(ctx, w, domain.Effect{Thread: "t", Key: "k"}),
			"retire":  d.Retire(ctx, w, domain.Effect{Thread: "t", Key: "k"}),
			"memory":  d.SaveMemory(ctx, w, domain.Memory{Project: "/p", Revision: 1}),
			"queued":  d.SaveQueued(ctx, w, domain.Submission{Thread: "t", Key: "k"}),
			"dequeue": d.RemoveQueued(ctx, w, domain.Effect{Thread: "t", Key: "k"}),
		} {
			if err == nil {
				t.Error(name, "foreign view")
			}
		}
		if _, err := d.Pending(ctx, w); err == nil {
			t.Error("scan with foreign view")
		}
		return nil
	}))
}

func TestTurnUpdateAndOrdering(t *testing.T) {
	d := teststore.New(t).Open(t)
	ctx := t.Context()
	must(t, d.RunWritable(ctx, func(w tx.WritableTx) error {
		for i, key := range []string{"z", "a"} {
			x := domain.Turn{Key: key, At: policy.Anchor{Thread: "t", Head: uint64(i)}, Status: domain.Running}
			must(t, d.SaveTurn(ctx, w, x))
			x.Status = domain.Completed
			must(t, d.SaveTurn(ctx, w, x))
			if err := d.SaveTurn(ctx, w, x); !errors.Is(err, domain.ErrStale) {
				t.Fatal(err)
			}
		}
		return nil
	}))
	must(t, d.RunReadOnly(ctx, func(r tx.ReadOnlyTx) error {
		got, err := d.History(ctx, r, "t")
		if err != nil || len(got) != 2 || got[0].Key != "z" || got[1].Key != "a" || got[1].Status != domain.Completed {
			t.Fatal(got, err)
		}
		return nil
	}))
}

func TestTurnIdentityAcrossThreadsAndRollback(t *testing.T) {
	d := teststore.New(t).Open(t)
	ctx := t.Context()
	v := domain.Turn{Key: "run", At: policy.Anchor{Thread: "one"}, Status: domain.Running}
	other := v
	other.At.Thread = "one-more"
	err := d.RunWritable(ctx, func(w tx.WritableTx) error {
		must(t, d.SaveTurn(ctx, w, v))
		if err := d.SaveTurn(ctx, w, other); !errors.Is(err, domain.ErrStale) {
			t.Fatal(err)
		}
		if items, err := d.History(ctx, w, "one"); err != nil || len(items) != 1 || items[0].Key != "run" {
			t.Fatal(items, err)
		}
		if items, err := d.History(ctx, w, "one-more"); err != nil || len(items) != 0 {
			t.Fatal(items, err)
		}
		return domain.ErrConflict
	})
	if !errors.Is(err, domain.ErrConflict) {
		t.Fatal(err)
	}
	must(t, d.RunWritable(ctx, func(w tx.WritableTx) error {
		must(t, d.SaveTurn(ctx, w, other))
		v.Key = "second"
		return d.SaveTurn(ctx, w, v)
	}))
	must(t, d.RunReadOnly(ctx, func(r tx.ReadOnlyTx) error {
		for id, key := range map[string]string{"one": "second", "one-more": "run"} {
			items, err := d.History(ctx, r, id)
			if err != nil || len(items) != 1 || items[0].Key != key {
				t.Fatal(id, items, err)
			}
			got, ok, err := d.Turn(ctx, r, key)
			if err != nil || !ok || got.At.Thread != id {
				t.Fatal(id, got, ok, err)
			}
		}
		return nil
	}))
}

func TestReservationIdentity(t *testing.T) {
	d := teststore.New(t).Open(t)
	ctx := t.Context()
	e := domain.Effect{Thread: "t", Key: "k"}
	must(t, d.RunWritable(ctx, func(w tx.WritableTx) error {
		must(t, d.Reserve(ctx, w, e))
		if err := d.Reserve(ctx, w, e); !errors.Is(err, domain.ErrBusy) {
			t.Fatal(err)
		}
		if err := d.Retire(ctx, w, domain.Effect{Thread: "t", Key: "different"}); !errors.Is(err, domain.ErrStale) {
			t.Fatal(err)
		}
		return nil
	}))
	must(t, d.RunWritable(ctx, func(w tx.WritableTx) error {
		must(t, d.Retire(ctx, w, e))
		if got, err := d.Pending(ctx, w); err != nil || len(got) != 0 {
			t.Fatal(got, err)
		}
		return nil
	}))
}

func TestAtomicQueueTransfer(t *testing.T) {
	d := teststore.New(t).Open(t)
	ctx := t.Context()
	item := domain.Submission{Thread: "t", Key: "k", Text: "first"}
	receipt := domain.Receipt{Key: "k", Fingerprint: "seen"}
	must(t, d.RunWritable(ctx, func(w tx.WritableTx) error {
		must(t, d.SaveQueued(ctx, w, item))
		must(t, d.SaveQueue(ctx, w, "t", queue.State{Keys: []string{"k"}}))
		if err := d.SaveQueued(ctx, w, domain.Submission{Thread: "other", Key: "k"}); !errors.Is(err, domain.ErrConflict) {
			t.Fatal(err)
		}
		if err := d.InsertReceipt(ctx, w, receipt); !errors.Is(err, domain.ErrConflict) {
			t.Fatal(err)
		}
		return nil
	}))
	must(t, d.RunWritable(ctx, func(w tx.WritableTx) error {
		q, err := d.Queue(ctx, w, "t")
		if err != nil || !slices.Equal(q.Keys, []string{"k"}) {
			t.Fatal(q, err)
		}
		if err := d.RemoveQueued(ctx, w, domain.Effect{Thread: "other", Key: "k"}); !errors.Is(err, queue.ErrMissing) {
			t.Fatal(err)
		}
		must(t, d.RemoveQueued(ctx, w, domain.Effect{Thread: "t", Key: "k"}))
		must(t, d.SaveQueue(ctx, w, "t", queue.State{}))
		must(t, d.InsertReceipt(ctx, w, receipt))
		if err := d.InsertReceipt(ctx, w, receipt); !errors.Is(err, domain.ErrDuplicate) {
			t.Fatal(err)
		}
		if err := d.SaveQueued(ctx, w, item); !errors.Is(err, domain.ErrConflict) {
			t.Fatal(err)
		}
		return nil
	}))
}

func TestMemoryIsolationAndRevision(t *testing.T) {
	d := teststore.New(t).Open(t)
	ctx := t.Context()
	must(t, d.RunWritable(ctx, func(w tx.WritableTx) error {
		x := domain.Memory{Project: "/p", Revision: 1, Notes: map[string]string{"a": "one"}}
		must(t, d.SaveMemory(ctx, w, x))
		x.Notes["a"] = "two"
		got, err := d.Memory(ctx, w, "/p")
		if err != nil || got.Notes["a"] != "one" {
			t.Fatal(got, err)
		}
		if err := d.SaveMemory(ctx, w, x); !errors.Is(err, domain.ErrStale) {
			t.Fatal(err)
		}
		return nil
	}))
}

func TestQuotaKeepsNewestObservation(t *testing.T) {
	d := teststore.New(t).Open(t)
	ctx := t.Context()
	granted := true
	x := domain.QuotaSnapshot{Provider: "a", Profile: "p", At: time.Unix(99, 0), Value: agent.Allowance{Allowed: &granted}}
	must(t, d.RunWritable(ctx, func(w tx.WritableTx) error {
		must(t, d.SaveQuota(ctx, w, x))
		x.At = time.Unix(1, 0)
		granted = false
		must(t, d.SaveQuota(ctx, w, x))
		got, err := d.Quotas(ctx, w)
		if err != nil || len(got) != 1 || !*got[0].Value.Allowed {
			t.Fatal(got, err)
		}
		return nil
	}))
}

func TestSessionBelongsToProfile(t *testing.T) {
	d := teststore.New(t).Open(t)
	ctx := t.Context()
	target := policy.Target{Provider: "a", Profile: "p"}
	s := policy.Session{ID: "id", At: policy.Anchor{Thread: "t", Target: target}}
	must(t, d.RunWritable(ctx, func(w tx.WritableTx) error {
		must(t, d.SaveSession(ctx, w, s))
		if got, err := d.Session(ctx, w, "t", target); err != nil || got != s {
			t.Fatal(got, err)
		}
		target.Profile = "other"
		if got, err := d.Session(ctx, w, "t", target); err != nil || got.ID != "" {
			t.Fatal(got, err)
		}
		return nil
	}))
}
