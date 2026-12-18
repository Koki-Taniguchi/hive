//go:build !journaltest

package teststore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
)

// Immutable, serialized values isolate callers without reusing the journal's
// indexes, copy functions, disk format, or OS locks. Only changed rows are
// staged. Failing, canceled and panicking callbacks publish no changes.
type rows map[string]json.RawMessage

type store struct {
	gate    chan struct{}
	data    rows
	commits bytes.Buffer
	locks   sync.Map // separate lifetime from a transaction
}

type client struct{ *store }

func New(testing.TB) *Fixture {
	s := &store{gate: make(chan struct{}, 1), data: make(rows)}
	return &Fixture{
		connect: func() (DB, error) { return &client{s}, nil },
		records: func() ([]byte, error) {
			s.gate <- struct{}{}
			defer func() { <-s.gate }()
			return bytes.Clone(s.commits.Bytes()), nil
		},
	}
}

func (*client) Close() error { return nil }

type view struct {
	owner *client
	edits rows
}

type reader struct {
	tx.ReadOnly
	*view
}
type writer struct {
	tx.Writable
	*view
}

func (db *client) RunReadOnly(ctx context.Context, fn func(tx.ReadOnlyTx) error) error {
	return db.run(ctx, func(v *view) error { return fn(reader{view: v}) })
}

func (db *client) RunWritable(ctx context.Context, fn func(tx.WritableTx) error) error {
	return db.run(ctx, func(v *view) error {
		v.edits = make(rows)
		return fn(writer{view: v})
	})
}

func (db *client) run(ctx context.Context, fn func(*view) error) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case db.gate <- struct{}{}:
	}
	defer func() { <-db.gate }()
	if err := ctx.Err(); err != nil {
		return err
	}
	v := &view{owner: db}
	defer func() { v.owner = nil }()
	if err := fn(v); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(v.edits) > 0 {
		if err := json.NewEncoder(&db.commits).Encode(v.edits); err != nil {
			return err
		}
		for k, x := range v.edits {
			if x == nil {
				delete(db.data, k)
			} else {
				db.data[k] = x
			}
		}
	}
	return nil
}

func (db *client) check(ctx context.Context, t tx.ReadOnlyTx) (*view, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var v *view
	switch token := t.(type) {
	case reader:
		v = token.view
	case writer:
		v = token.view
	}
	if v == nil || v.owner != db {
		return nil, errors.New("expired or foreign test transaction")
	}
	return v, nil
}

func load[T any](ctx context.Context, db *client, t tx.ReadOnlyTx, k string) (T, bool, error) {
	var x T
	v, err := db.check(ctx, t)
	if err != nil {
		return x, false, err
	}
	b, ok := v.edits[k]
	if !ok {
		b = db.data[k]
	}
	if b == nil {
		return x, false, nil
	}
	err = json.Unmarshal(b, &x)
	return x, err == nil, err
}

func scan[T any](ctx context.Context, db *client, t tx.ReadOnlyTx, prefix string) ([]T, error) {
	v, err := db.check(ctx, t)
	if err != nil {
		return nil, err
	}
	all := db.data
	if len(v.edits) > 0 {
		all = maps.Clone(all)
		maps.Copy(all, v.edits)
	}
	var found []T
	for k, b := range all {
		if b != nil && strings.HasPrefix(k, prefix) {
			var x T
			if err := json.Unmarshal(b, &x); err != nil {
				return nil, err
			}
			found = append(found, x)
		}
	}
	return found, nil
}

func (db *client) put(ctx context.Context, t tx.WritableTx, k string, x any) error {
	v, err := db.check(ctx, t)
	if err != nil {
		return err
	}
	if x == nil {
		v.edits[k] = nil
		return nil
	}
	data, err := json.Marshal(x)
	if err != nil {
		return err
	}
	v.edits[k] = data
	return nil
}

func (db *client) lock(ctx context.Context, key string, exclusive bool) (func(), bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	val, _ := db.locks.LoadOrStore(key, new(sync.RWMutex))
	lock := val.(*sync.RWMutex)
	try, release := lock.TryRLock, lock.RUnlock
	if exclusive {
		try, release = lock.TryLock, lock.Unlock
	}
	if !try() {
		return nil, false, nil
	}
	return sync.OnceFunc(release), true, nil
}
func (db *client) TryThreadLock(ctx context.Context, id string) (func(), bool, error) {
	return db.lock(ctx, "thread/"+id, true)
}
func (db *client) TryWorkspace(ctx context.Context, dir string, exclusive bool) (func(), bool, error) {
	return db.lock(ctx, "workspace/"+filepath.Clean(dir), exclusive)
}
func (db *client) TryUseProvider(ctx context.Context, name string) (func(), bool, error) {
	return db.lock(ctx, "provider/"+name, false)
}
func (db *client) TryUpgrade(ctx context.Context, name string) (func(), bool, error) {
	return db.lock(ctx, "provider/"+name, true)
}
