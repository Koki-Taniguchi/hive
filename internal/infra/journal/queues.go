package journal

import (
	"context"
	"errors"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/queue"
)

func (db *DB) Queue(ctx context.Context, t tx.ReadOnlyTx, id string) (queue.State, error) {
	v, err := db.handle(ctx, t)
	if err != nil {
		return queue.State{}, err
	}
	s, _ := lookup(db.data.Queues, v.staged.Queues, id)
	return s.Clone(), nil
}

func (db *DB) Queued(ctx context.Context, t tx.ReadOnlyTx, key string) (domain.Submission, bool, error) {
	v, err := db.handle(ctx, t)
	if err != nil {
		return domain.Submission{}, false, err
	}
	item, _ := lookup(db.data.Queued, v.staged.Queued, key)
	return item, item.Key != "", nil
}

func (db *DB) SaveQueue(ctx context.Context, t tx.WritableTx, id string, s queue.State) error {
	v, err := db.handle(ctx, t)
	if err != nil {
		return err
	}
	if id == "" {
		return errors.New("missing queue identity")
	}
	v.staged.Queues[id] = s.Clone()
	return nil
}

func (db *DB) SaveQueued(ctx context.Context, t tx.WritableTx, item domain.Submission) error {
	v, err := db.handle(ctx, t)
	if err != nil {
		return err
	}
	if item.Key == "" || item.Thread == "" || item.Project != "" {
		return errors.New("invalid queued request identity")
	}
	if _, ok := lookup(db.data.Receipts, v.staged.Receipts, item.Key); ok {
		return domain.ErrConflict
	}
	prior, _ := lookup(db.data.Queued, v.staged.Queued, item.Key)
	if prior.Key != "" && prior.Thread != item.Thread {
		return domain.ErrConflict
	}
	v.staged.Queued[item.Key] = item
	return nil
}

func (db *DB) RemoveQueued(ctx context.Context, t tx.WritableTx, e domain.Effect) error {
	v, err := db.handle(ctx, t)
	if err != nil {
		return err
	}
	item, _ := lookup(db.data.Queued, v.staged.Queued, e.Key)
	if item.Key == "" || item.Thread != e.Thread {
		return queue.ErrMissing
	}
	v.staged.Queued[e.Key] = domain.Submission{}
	return nil
}
