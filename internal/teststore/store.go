// Package teststore supplies the same fixture to application tests with two
// independent backends. Production code must never import it.
package teststore

import (
	"context"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain/repository"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
)

// DB combines only the ports needed to wire the service under test.
type DB interface {
	tx.Runner
	tx.Locker
	repository.Threads
	repository.Conversation
	repository.Sessions
	repository.Receipts
	repository.Outbox
	repository.Queues
	repository.Memories
	repository.Quotas
	TryWorkspace(context.Context, string, bool) (func(), bool, error)
	TryUseProvider(context.Context, string) (func(), bool, error)
	TryUpgrade(context.Context, string) (func(), bool, error)
	Close() error
}

// Fixture is private to one test. Clients opened on the same fixture share
// committed rows and locks. Open registers a cleanup for each client.
type Fixture struct {
	connect func() (DB, error)
	records func() ([]byte, error)
}

func (f *Fixture) Open(t testing.TB) DB {
	t.Helper()
	db, err := f.connect()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	return db
}

// Records is for negative assertions on what crossed the storage boundary.
// Both backends return one JSON line per non-empty write transaction.
func (f *Fixture) Records(t testing.TB) string {
	t.Helper()
	data, err := f.records()
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
