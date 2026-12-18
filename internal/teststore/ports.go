//go:build !journaltest

package teststore

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/queue"
)

var invalid = errors.New("invalid test record")

func (db *client) Thread(ctx context.Context, t tx.ReadOnlyTx, id string) (domain.Thread, bool, error) {
	return load[domain.Thread](ctx, db, t, "thread/"+id)
}
func (db *client) Threads(ctx context.Context, t tx.ReadOnlyTx) ([]domain.Thread, error) {
	items, err := scan[domain.Thread](ctx, db, t, "thread/")
	slices.SortFunc(items, func(a, b domain.Thread) int { return cmp.Or(b.Updated.Compare(a.Updated), strings.Compare(a.ID, b.ID)) })
	return items, err
}
func (db *client) SaveThread(ctx context.Context, t tx.WritableTx, x domain.Thread) error {
	if x.ID == "" || x.Project == "" {
		return invalid
	}
	return db.put(ctx, t, "thread/"+x.ID, x)
}

// Keep the global key unique but only decode the turns of the selected
// thread. Both records are staged in the same transaction.
func historyPrefix(id string) string { return "turn/" + strconv.Itoa(len(id)) + "/" + id + "/" }

func (db *client) Turn(ctx context.Context, t tx.ReadOnlyTx, k string) (domain.Turn, bool, error) {
	id, ok, err := load[string](ctx, db, t, "owner/"+k)
	if err != nil || !ok {
		return domain.Turn{}, false, err
	}
	return load[domain.Turn](ctx, db, t, historyPrefix(id)+k)
}
func (db *client) History(ctx context.Context, t tx.ReadOnlyTx, id string) ([]domain.Turn, error) {
	items, err := scan[domain.Turn](ctx, db, t, historyPrefix(id))
	slices.SortFunc(items, func(a, b domain.Turn) int {
		return cmp.Or(cmp.Compare(a.At.Epoch, b.At.Epoch), cmp.Compare(a.At.Head, b.At.Head), strings.Compare(a.Key, b.Key))
	})
	return items, err
}
func (db *client) SaveTurn(ctx context.Context, t tx.WritableTx, x domain.Turn) error {
	if x.Key == "" || x.At.Thread == "" {
		return invalid
	}
	old, ok, err := db.Turn(ctx, t, x.Key)
	if err != nil {
		return err
	}
	if ok && (old.Status != domain.Running || x.At != old.At) {
		return domain.ErrStale
	}
	if err := db.put(ctx, t, historyPrefix(x.At.Thread)+x.Key, x); err != nil || ok {
		return err
	}
	return db.put(ctx, t, "owner/"+x.Key, x.At.Thread)
}

func session(id string, target policy.Target) string {
	return "session/" + id + "\x00" + target.Provider + "\x00" + target.Profile
}
func (db *client) Session(ctx context.Context, t tx.ReadOnlyTx, id string, target policy.Target) (policy.Session, error) {
	x, _, err := load[policy.Session](ctx, db, t, session(id, target))
	return x, err
}
func (db *client) SaveSession(ctx context.Context, t tx.WritableTx, x policy.Session) error {
	if x.ID == "" || x.At.Thread == "" {
		return invalid
	}
	return db.put(ctx, t, session(x.At.Thread, x.At.Target), x)
}

func (db *client) Receipt(ctx context.Context, t tx.ReadOnlyTx, k string) (domain.Receipt, bool, error) {
	return load[domain.Receipt](ctx, db, t, "receipt/"+k)
}
func (db *client) InsertReceipt(ctx context.Context, t tx.WritableTx, x domain.Receipt) error {
	if x.Key == "" || x.Fingerprint == "" {
		return invalid
	}
	if _, ok, err := db.Receipt(ctx, t, x.Key); err != nil {
		return err
	} else if ok {
		return domain.ErrDuplicate
	}
	if _, ok, err := db.Queued(ctx, t, x.Key); err != nil {
		return err
	} else if ok {
		return domain.ErrConflict
	}
	return db.put(ctx, t, "receipt/"+x.Key, x)
}

func (db *client) Pending(ctx context.Context, t tx.ReadOnlyTx) ([]domain.Effect, error) {
	return scan[domain.Effect](ctx, db, t, "effect/")
}
func (db *client) FindEffect(ctx context.Context, t tx.ReadOnlyTx, id string) (domain.Effect, bool, error) {
	x, ok, err := load[domain.Effect](ctx, db, t, "effect/"+id)
	x.Thread = id
	return x, ok, err
}
func (db *client) Reserve(ctx context.Context, t tx.WritableTx, x domain.Effect) error {
	if x.Thread == "" || x.Key == "" {
		return invalid
	}
	if _, ok, err := db.FindEffect(ctx, t, x.Thread); err != nil {
		return err
	} else if ok {
		return domain.ErrBusy
	}
	return db.put(ctx, t, "effect/"+x.Thread, x)
}
func (db *client) Retire(ctx context.Context, t tx.WritableTx, x domain.Effect) error {
	old, ok, err := db.FindEffect(ctx, t, x.Thread)
	if err != nil {
		return err
	}
	if !ok || x != old {
		return domain.ErrStale
	}
	return db.put(ctx, t, "effect/"+x.Thread, nil)
}

func (db *client) Memory(ctx context.Context, t tx.ReadOnlyTx, project string) (domain.Memory, error) {
	x, _, err := load[domain.Memory](ctx, db, t, "memory/"+project)
	x.Project = project
	return x, err
}
func (db *client) SaveMemory(ctx context.Context, t tx.WritableTx, x domain.Memory) error {
	old, err := db.Memory(ctx, t, x.Project)
	if err != nil {
		return err
	}
	if x.Project == "" || x.Revision != old.Revision+1 {
		return domain.ErrStale
	}
	return db.put(ctx, t, "memory/"+x.Project, x)
}
func (db *client) Quotas(ctx context.Context, t tx.ReadOnlyTx) ([]domain.QuotaSnapshot, error) {
	return scan[domain.QuotaSnapshot](ctx, db, t, "quota/")
}
func (db *client) SaveQuota(ctx context.Context, t tx.WritableTx, x domain.QuotaSnapshot) error {
	if x.Provider == "" || x.Profile == "" || strings.ContainsRune(x.Provider, 0) || x.At.IsZero() || len(x.Value.Windows) == 0 && x.Value.Allowed == nil && x.Value.Resets == nil {
		return invalid
	}
	k := "quota/" + x.Provider + "\x00" + x.Profile
	old, ok, err := load[domain.QuotaSnapshot](ctx, db, t, k)
	if err != nil || ok && old.At.After(x.At) {
		return err
	}
	return db.put(ctx, t, k, x)
}

func (db *client) Queue(ctx context.Context, t tx.ReadOnlyTx, id string) (queue.State, error) {
	x, _, err := load[queue.State](ctx, db, t, "queue/"+id)
	return x, err
}
func (db *client) Queued(ctx context.Context, t tx.ReadOnlyTx, k string) (domain.Submission, bool, error) {
	return load[domain.Submission](ctx, db, t, "queued/"+k)
}
func (db *client) SaveQueue(ctx context.Context, t tx.WritableTx, id string, x queue.State) error {
	if id == "" {
		return invalid
	}
	if len(x.Keys) == 0 {
		return db.put(ctx, t, "queue/"+id, nil)
	}
	return db.put(ctx, t, "queue/"+id, x)
}
func (db *client) SaveQueued(ctx context.Context, t tx.WritableTx, x domain.Submission) error {
	if x.Key == "" || x.Thread == "" || x.Project != "" {
		return invalid
	}
	if _, ok, err := db.Receipt(ctx, t, x.Key); err != nil {
		return err
	} else if ok {
		return domain.ErrConflict
	}
	if old, ok, err := db.Queued(ctx, t, x.Key); err != nil {
		return err
	} else if ok && old.Thread != x.Thread {
		return domain.ErrConflict
	}
	return db.put(ctx, t, "queued/"+x.Key, x)
}
func (db *client) RemoveQueued(ctx context.Context, t tx.WritableTx, x domain.Effect) error {
	old, ok, err := db.Queued(ctx, t, x.Key)
	if err != nil {
		return err
	}
	if !ok || x.Thread != old.Thread {
		return queue.ErrMissing
	}
	return db.put(ctx, t, "queued/"+x.Key, nil)
}
