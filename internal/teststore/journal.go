//go:build journaltest

package teststore

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/infra/journal"
)

// New runs the same contract on disk when explicitly requested.
func New(t testing.TB) *Fixture {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "hive")
	return &Fixture{
		connect: func() (DB, error) { return journal.Open(dir) },
		records: func() ([]byte, error) { return os.ReadFile(filepath.Join(dir, "transactions.jsonl")) },
	}
}
