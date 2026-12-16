package journal

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"strings"

	"hive/internal/domain"
	"hive/internal/domain/repository"
	"hive/internal/domain/tx"
	"hive/internal/policy"
)

var (
	_            repository.Threads      = (*DB)(nil)
	_            repository.Conversation = (*DB)(nil)
	_            repository.Receipts     = (*DB)(nil)
	_            repository.Sessions     = (*DB)(nil)
	_            repository.Outbox       = (*DB)(nil)
	_            repository.Memories     = (*DB)(nil)
	_            tx.Runner               = (*DB)(nil)
	_            tx.Locker               = (*DB)(nil)
	ErrForeignTx                         = errors.New("expired or foreign transaction")
)

// A batch is one journal record, regardless of how many repositories changed.
// An empty effect key is a tombstone. Other changes are replacement values.
// No map or slice in a committed batch may be handed to a caller by reference.
type batch struct {
	Threads  map[string]domain.Thread  `json:"threads,omitempty"`
	Turns    map[string]domain.Turn    `json:"turns,omitempty"`
	Sessions map[string]policy.Session `json:"sessions,omitempty"`
	Receipts map[string]domain.Receipt `json:"receipts,omitempty"`
	Effects  map[string]string         `json:"effects,omitempty"`
	Memories map[string]domain.Memory  `json:"memories,omitempty"`
}

func newBatch() batch {
	return batch{Threads: make(map[string]domain.Thread), Turns: make(map[string]domain.Turn),
		Sessions: make(map[string]policy.Session), Receipts: make(map[string]domain.Receipt),
		Effects: make(map[string]string), Memories: make(map[string]domain.Memory)}
}

func (b batch) empty() bool {
	return len(b.Threads)+len(b.Turns)+len(b.Sessions)+len(b.Receipts)+len(b.Effects)+len(b.Memories) == 0
}

func (db *DB) apply(b batch) {
	for id, turn := range b.Turns {
		if _, ok := db.data.Turns[id]; !ok {
			thread := turn.At.Thread
			db.index[thread] = append(db.index[thread], id)
		}
	}
	maps.Copy(db.data.Threads, b.Threads)
	maps.Copy(db.data.Turns, b.Turns)
	maps.Copy(db.data.Sessions, b.Sessions)
	maps.Copy(db.data.Receipts, b.Receipts)
	maps.Copy(db.data.Memories, b.Memories)
	for id, key := range b.Effects {
		if key == "" {
			delete(db.data.Effects, id)
		} else {
			db.data.Effects[id] = key
		}
	}
}

type view struct {
	db     *DB
	staged batch
}
type readTx struct {
	tx.ReadOnly
	*view
}
type writeTx struct {
	tx.Writable
	*view
}

func (db *DB) handle(ctx context.Context, token tx.ReadOnlyTx) (*view, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var v *view
	switch t := token.(type) {
	case readTx:
		v = t.view
	case writeTx:
		v = t.view
	}
	if v == nil || v.db != db {
		return nil, ErrForeignTx
	}
	return v, nil
}

func lookup[T any](before, after map[string]T, k string) (T, bool) {
	if x, ok := after[k]; ok {
		return x, true
	}
	x, ok := before[k]
	return x, ok
}

func merged[T any](before, after map[string]T) map[string]T {
	if len(after) == 0 {
		return before
	}
	x := maps.Clone(before)
	maps.Copy(x, after)
	return x
}

func (db *DB) Thread(ctx context.Context, t tx.ReadOnlyTx, id string) (domain.Thread, bool, error) {
	v, err := db.handle(ctx, t)
	if err != nil {
		return domain.Thread{}, false, err
	}
	x, ok := lookup(db.data.Threads, v.staged.Threads, id)
	return x, ok, nil
}

func (db *DB) Threads(ctx context.Context, t tx.ReadOnlyTx) ([]domain.Thread, error) {
	v, err := db.handle(ctx, t)
	if err != nil {
		return nil, err
	}
	out := slices.Collect(maps.Values(merged(db.data.Threads, v.staged.Threads)))
	slices.SortFunc(out, func(a, b domain.Thread) int {
		if cmp := b.Updated.Compare(a.Updated); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out, nil
}

func (db *DB) SaveThread(ctx context.Context, t tx.WritableTx, x domain.Thread) error {
	v, err := db.handle(ctx, t)
	if err != nil {
		return err
	}
	if x.ID == "" || x.Project == "" {
		return errors.New("missing thread identity")
	}
	v.staged.Threads[x.ID] = x
	return nil
}

func copyPtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func copyTurn(x domain.Turn) domain.Turn {
	u := &x.Reply.Usage
	u.SessionTokens = copyPtr(u.SessionTokens)
	u.Tokens = copyPtr(u.Tokens)
	u.Context = copyPtr(u.Context)
	u.Capacity = copyPtr(u.Capacity)
	u.Limits = slices.Clone(u.Limits)
	for i := range u.Limits {
		u.Limits[i].ResetsAt = copyPtr(u.Limits[i].ResetsAt)
	}
	return x
}

func (db *DB) Turn(ctx context.Context, t tx.ReadOnlyTx, key string) (domain.Turn, bool, error) {
	v, err := db.handle(ctx, t)
	if err != nil {
		return domain.Turn{}, false, err
	}
	x, ok := lookup(db.data.Turns, v.staged.Turns, key)
	return copyTurn(x), ok, nil
}

func compareTurn(a, b domain.Turn) int {
	if n := cmp.Compare(a.At.Epoch, b.At.Epoch); n != 0 {
		return n
	}
	if n := cmp.Compare(a.At.Head, b.At.Head); n != 0 {
		return n
	}
	return strings.Compare(a.Key, b.Key)
}

func (db *DB) History(ctx context.Context, t tx.ReadOnlyTx, id string) ([]domain.Turn, error) {
	v, err := db.handle(ctx, t)
	if err != nil {
		return nil, err
	}
	out := make([]domain.Turn, 0, len(db.index[id]))
	for _, key := range db.index[id] {
		x, _ := lookup(db.data.Turns, v.staged.Turns, key)
		out = append(out, copyTurn(x))
	}
	for key, x := range v.staged.Turns {
		if _, exists := db.data.Turns[key]; !exists && x.At.Thread == id {
			out = append(out, copyTurn(x))
		}
	}
	slices.SortFunc(out, compareTurn)
	return out, nil
}

func (db *DB) SaveTurn(ctx context.Context, t tx.WritableTx, x domain.Turn) error {
	v, err := db.handle(ctx, t)
	if err != nil {
		return err
	}
	if x.Key == "" || x.At.Thread == "" {
		return errors.New("missing turn identity")
	}
	if prev, ok := lookup(db.data.Turns, v.staged.Turns, x.Key); ok && (prev.At != x.At || prev.Status != domain.Running) {
		return domain.ErrStale
	}
	v.staged.Turns[x.Key] = copyTurn(x)
	return nil
}

func (db *DB) Receipt(ctx context.Context, t tx.ReadOnlyTx, key string) (domain.Receipt, bool, error) {
	v, err := db.handle(ctx, t)
	if err != nil {
		return domain.Receipt{}, false, err
	}
	x, ok := lookup(db.data.Receipts, v.staged.Receipts, key)
	return x, ok, nil
}

func (db *DB) InsertReceipt(ctx context.Context, t tx.WritableTx, x domain.Receipt) error {
	v, err := db.handle(ctx, t)
	if err != nil {
		return err
	}
	if x.Key == "" || x.Fingerprint == "" {
		return errors.New("invalid receipt")
	}
	if _, ok := lookup(db.data.Receipts, v.staged.Receipts, x.Key); ok {
		return domain.ErrDuplicate
	}
	v.staged.Receipts[x.Key] = x
	return nil
}

func sessionKey(id string, target policy.Target) string {
	return id + "\x00" + target.Provider + "\x00" + target.Profile
}

func (db *DB) Session(ctx context.Context, t tx.ReadOnlyTx, id string, target policy.Target) (policy.Session, error) {
	v, err := db.handle(ctx, t)
	if err != nil {
		return policy.Session{}, err
	}
	x, _ := lookup(db.data.Sessions, v.staged.Sessions, sessionKey(id, target))
	return x, nil
}

func (db *DB) SaveSession(ctx context.Context, t tx.WritableTx, x policy.Session) error {
	v, err := db.handle(ctx, t)
	if err != nil {
		return err
	}
	if x.ID == "" || x.At.Thread == "" {
		return errors.New("missing native session identity")
	}
	v.staged.Sessions[sessionKey(x.At.Thread, x.At.Target)] = x
	return nil
}

func (db *DB) Memory(ctx context.Context, t tx.ReadOnlyTx, dir string) (domain.Memory, error) {
	v, err := db.handle(ctx, t)
	if err != nil {
		return domain.Memory{}, err
	}
	x, _ := lookup(db.data.Memories, v.staged.Memories, dir)
	x.Project = dir
	x.Notes = maps.Clone(x.Notes)
	return x, nil
}

func (db *DB) SaveMemory(ctx context.Context, t tx.WritableTx, x domain.Memory) error {
	v, err := db.handle(ctx, t)
	if err != nil {
		return err
	}
	prev, _ := lookup(db.data.Memories, v.staged.Memories, x.Project)
	if x.Project == "" || x.Revision != prev.Revision+1 {
		return domain.ErrStale
	}
	x.Notes = maps.Clone(x.Notes)
	v.staged.Memories[x.Project] = x
	return nil
}

func (db *DB) Pending(ctx context.Context, t tx.ReadOnlyTx) ([]domain.Effect, error) {
	v, err := db.handle(ctx, t)
	if err != nil {
		return nil, err
	}
	var out []domain.Effect
	for id, key := range merged(db.data.Effects, v.staged.Effects) {
		if key != "" {
			out = append(out, domain.Effect{Thread: id, Key: key})
		}
	}
	return out, nil
}
func (db *DB) FindEffect(ctx context.Context, t tx.ReadOnlyTx, id string) (domain.Effect, bool, error) {
	v, err := db.handle(ctx, t)
	if err != nil {
		return domain.Effect{}, false, err
	}
	key, _ := lookup(db.data.Effects, v.staged.Effects, id)
	return domain.Effect{Thread: id, Key: key}, key != "", nil
}
func (db *DB) Reserve(ctx context.Context, t tx.WritableTx, x domain.Effect) error {
	v, err := db.handle(ctx, t)
	if err != nil {
		return err
	}
	if x.Thread == "" || x.Key == "" {
		return errors.New("empty reservation")
	}
	if k, _ := lookup(db.data.Effects, v.staged.Effects, x.Thread); k != "" {
		return domain.ErrBusy
	}
	v.staged.Effects[x.Thread] = x.Key
	return nil
}
func (db *DB) Retire(ctx context.Context, t tx.WritableTx, x domain.Effect) error {
	v, err := db.handle(ctx, t)
	if err != nil {
		return err
	}
	if k, _ := lookup(db.data.Effects, v.staged.Effects, x.Thread); k == "" || k != x.Key {
		return domain.ErrStale
	}
	v.staged.Effects[x.Thread] = ""
	return nil
}
