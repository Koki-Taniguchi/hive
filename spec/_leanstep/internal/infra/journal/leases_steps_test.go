package journal_test

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain/repository"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/infra/journal"
	"github.com/Koki-Taniguchi/leanstep"
)

type leases struct {
	Users    int  `json:"users"`
	Updating bool `json:"updating"`
	Alone    bool `json:"alone"`
}

var _ = leanstep.NotCompared("the store and the locks on threads and directories are not part of the update lock",
	(*tx.Runner)(nil), (*tx.Locker)(nil), (*journal.DB).TryWorkspace,
	(*repository.Threads)(nil), (*repository.Conversation)(nil), (*repository.Sessions)(nil), (*repository.Receipts)(nil),
	(*repository.Outbox)(nil), (*repository.Quotas)(nil), (*repository.Memories)(nil), (*repository.Queues)(nil))

func TestLeases(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "hive")
	var dbs [2]*journal.DB
	for i := range dbs {
		db, err := journal.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		dbs[i] = db
	}
	count := 0
	leanstep.All(t, leanstep.Start(t, "leases"), 6, []string{"start", "finish", "upgrade", "unlock"},
		func(events []string) ([]leases, error) {
			count++
			return replay(t, dbs[0], dbs[1], fmt.Sprint(count), events)
		})
}

func replay(t *testing.T, user, updater *journal.DB, name string, events []string) (out []leases, err error) {
	var users []func()
	var install, alone func()
	unlock := func() {
		if alone != nil {
			alone()
		}
		if install != nil {
			install()
		}
		install, alone = nil, nil
	}
	defer func() {
		unlock()
		for _, end := range users {
			end()
		}
	}()
	for _, event := range events {
		var end func()
		var ok bool
		switch event {
		case "start":
			if end, ok, err = user.TryUseProvider(t.Context(), name); ok {
				users = append(users, end)
			}
		case "finish":
			if len(users) > 0 {
				users[0]()
				users = users[1:]
			}
		case "upgrade": // the order of upgrade.Service
			if end, ok, err = updater.TryInstall(t.Context(), name); ok {
				install = end
				if end, ok, err = updater.TryUpgrade(t.Context(), name); ok {
					alone = end
				}
			}
		case "unlock":
			unlock()
		}
		if err != nil {
			return nil, err
		}
		out = append(out, leases{len(users), install != nil, alone != nil})
	}
	return out, nil
}
