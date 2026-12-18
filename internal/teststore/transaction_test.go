package teststore_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/teststore"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestAbortDoesNotCommit(t *testing.T) {
	for _, reason := range []string{"error", "cancel", "panic"} {
		t.Run(reason, func(t *testing.T) {
			f := teststore.New(t)
			a, b := f.Open(t), f.Open(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			stop := errors.New("abort")
			func() {
				if reason == "panic" {
					defer func() {
						if recover() != stop {
							t.Fatal("panic lost")
						}
					}()
				}
				err := a.RunWritable(ctx, func(w tx.WritableTx) error {
					must(t, a.SaveThread(ctx, w, domain.Thread{ID: "one", Project: "/p"}))
					must(t, a.Reserve(ctx, w, domain.Effect{Thread: "one", Key: "r"}))
					switch reason {
					case "panic":
						panic(stop)
					case "cancel":
						cancel()
						return nil
					}
					return stop
				})
				if reason == "cancel" {
					stop = context.Canceled
				}
				if !errors.Is(err, stop) {
					t.Fatalf("got %v, want %v", err, stop)
				}
			}()
			must(t, b.RunReadOnly(t.Context(), func(r tx.ReadOnlyTx) error {
				if _, ok, err := b.Thread(t.Context(), r, "one"); ok || err != nil {
					t.Fatal("thread committed", err)
				}
				if pending, err := b.Pending(t.Context(), r); len(pending) != 0 || err != nil {
					t.Fatal("reservation committed", err)
				}
				return nil
			}))
			if f.Records(t) != "" {
				t.Fatal("abort produced a record")
			}
		})
	}
}

func TestTransactionScope(t *testing.T) {
	f := teststore.New(t)
	a, b := f.Open(t), f.Open(t)
	ctx := t.Context()
	var expired tx.WritableTx
	must(t, a.RunWritable(ctx, func(w tx.WritableTx) error {
		expired = w
		if _, _, err := b.Thread(ctx, w, "a"); err == nil {
			t.Fatal("foreign view")
		}
		return nil
	}))
	if _, _, err := a.Thread(ctx, expired, "a"); err == nil {
		t.Fatal("expired view")
	}
	must(t, a.RunReadOnly(ctx, func(r tx.ReadOnlyTx) error {
		if _, ok := r.(tx.WritableTx); ok {
			t.Fatal("read-only view can write")
		}
		return nil
	}))
	if f.Records(t) != "" {
		t.Fatal("no-op produced a record")
	}
}

func TestCanceledCalls(t *testing.T) {
	d := teststore.New(t).Open(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := d.RunReadOnly(ctx, func(tx.ReadOnlyTx) error { t.Fatal("entered transaction"); return nil }); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, ok, err := d.TryThreadLock(ctx, "one"); ok || !errors.Is(err, context.Canceled) {
		t.Fatal(ok, err)
	}
	must(t, d.RunWritable(t.Context(), func(w tx.WritableTx) error {
		if _, _, err := d.Thread(ctx, w, "one"); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if err := d.SaveThread(ctx, w, domain.Thread{ID: "one", Project: "/p"}); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		return nil
	}))
}

func TestReadersAndWritersShareALease(t *testing.T) {
	f := teststore.New(t)
	a, b := f.Open(t), f.Open(t)
	ctx := t.Context()
	for _, name := range []string{"provider", "workspace", "thread"} {
		t.Run(name, func(t *testing.T) {
			take := func(db teststore.DB, exclusive, want bool) func() {
				t.Helper()
				var release func()
				var ok bool
				var err error
				switch name {
				case "provider":
					if exclusive {
						release, ok, err = db.TryUpgrade(ctx, "codex")
					} else {
						release, ok, err = db.TryUseProvider(ctx, "codex")
					}
				case "workspace":
					release, ok, err = db.TryWorkspace(ctx, "/p", exclusive)
				case "thread":
					release, ok, err = db.TryThreadLock(ctx, "one")
				}
				if err != nil || ok != want || (release != nil) != ok {
					t.Fatal("exclusive", exclusive, "acquired", ok, err)
				}
				return release
			}
			release := take(a, false, true)
			defer release()
			if name != "thread" {
				take(b, false, true)()
			}
			take(b, true, false)
			release()
			writer := take(b, true, true)
			defer writer()
			take(a, false, false)
		})
	}
}

func TestThreadListAndTransactionRecord(t *testing.T) {
	f := teststore.New(t)
	d := f.Open(t)
	ctx := t.Context()
	must(t, d.RunWritable(ctx, func(w tx.WritableTx) error {
		for _, id := range []string{"b", "a"} {
			must(t, d.SaveThread(ctx, w, domain.Thread{ID: id, Project: "/example"}))
		}
		got, err := d.Threads(ctx, w)
		if err != nil || len(got) != 2 || got[0].ID != "a" || got[1].ID != "b" {
			t.Fatal(got, err)
		}
		return nil
	}))
	if raw := f.Records(t); strings.Count(raw, "\n") != 1 || !strings.Contains(raw, "/example") {
		t.Fatal(raw)
	}
}
