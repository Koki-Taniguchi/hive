// Package journal stores local transactions as checksummed append-only records.
// File locks arbitrate between processes. Each handle replays only new records.
package journal

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
)

const (
	version   = 1
	maxRecord = 16 << 20
	filename  = "transactions.jsonl"
)

var ErrCorrupt = errors.New("invalid journal record")

// fileIO is also the fault-injection boundary for a torn write or failed sync.
type fileIO interface {
	io.ReaderAt
	io.WriterAt
	Stat() (os.FileInfo, error)
	Sync() error
	Truncate(int64) error
}

type DB struct {
	// gate protects this handle's projection and file lock. No long-running
	// operations may occur in a callback.
	gate     chan struct{}
	dir      string
	file     *os.File
	io       fileIO
	offset   int64
	sequence uint64
	chain    string
	data     batch
	index    map[string][]string
	poison   error
}

type frame struct {
	Body   json.RawMessage `json:"record"`
	SHA256 string          `json:"sha256"`
}

type record struct {
	Version  int    `json:"v"`
	Sequence uint64 `json:"seq"`
	Previous string `json:"previous"`
	Changes  batch  `json:"changes"`
}

func privateDir(path string) error {
	if err := os.MkdirAll(path, 0700); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return fmt.Errorf("hive requires a private directory owned by the current user (0700): %s", path)
	}
	return nil
}

func openPrivate(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	stat := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || stat.Uid != uint32(os.Geteuid()) || stat.Nlink != 1 {
		f.Close()
		return nil, fmt.Errorf("unsafe hive file: %s", path)
	}
	return f, nil
}

func Open(dir string) (*DB, error) {
	if !filepath.IsAbs(dir) {
		return nil, errors.New("hive data path must be absolute")
	}
	if err := privateDir(dir); err != nil {
		return nil, err
	}
	if err := privateDir(filepath.Join(dir, "locks")); err != nil {
		return nil, err
	}
	f, err := openPrivate(filepath.Join(dir, filename))
	if err != nil {
		return nil, err
	}
	root, err := os.Open(dir)
	if err == nil {
		err = root.Sync()
		root.Close()
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return &DB{dir: dir, file: f, io: f, gate: make(chan struct{}, 1), data: newBatch(), index: map[string][]string{}}, nil
}

func (db *DB) Close() error {
	db.gate <- struct{}{}
	defer func() { <-db.gate }()
	db.poison = os.ErrClosed
	return db.file.Close()
}

func lock(ctx context.Context, f *os.File, mode int, wait bool) (bool, error) {
	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		err := syscall.Flock(int(f.Fd()), mode|syscall.LOCK_NB)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return err == nil, err
		}
		if !wait {
			return false, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func (db *DB) TryThreadLock(ctx context.Context, id string) (func(), bool, error) {
	if id == "" {
		return nil, false, errors.New("empty thread lock identity")
	}
	return db.tryLock(ctx, id, syscall.LOCK_EX)
}

// Ordinary turns can share a directory. Taking checkpoints, restoring
// files or switching branches requires exclusive ownership.
func (db *DB) TryWorkspace(ctx context.Context, dir string, exclusive bool) (func(), bool, error) {
	mode := syscall.LOCK_SH
	if exclusive {
		mode = syscall.LOCK_EX
	}
	return db.tryLock(ctx, "@workspace/"+filepath.Clean(dir), mode)
}

// Active invocations hold a shared lock until the provider exits.
func (db *DB) TryUseProvider(ctx context.Context, name string) (func(), bool, error) {
	return db.tryLock(ctx, "@provider/"+name, syscall.LOCK_SH)
}

// One updater at a time may run for each CLI, whether or not the CLI is in use.
func (db *DB) TryInstall(ctx context.Context, name string) (func(), bool, error) {
	return db.tryLock(ctx, "@install/"+name, syscall.LOCK_EX)
}

// TryUpgrade holds an idle CLI alone, so no invocation starts meanwhile.
func (db *DB) TryUpgrade(ctx context.Context, name string) (func(), bool, error) {
	return db.tryLock(ctx, "@provider/"+name, syscall.LOCK_EX)
}

func (db *DB) tryLock(ctx context.Context, id string, mode int) (func(), bool, error) {
	// Never use caller-supplied text as a path component. Keep lock files
	// around so a second open can never lock a replacement inode.
	name := fmt.Sprintf("%x.lock", sha256.Sum256([]byte(id)))
	f, err := openPrivate(filepath.Join(db.dir, "locks", name))
	if err != nil {
		return nil, false, err
	}
	ok, err := lock(ctx, f, mode, false)
	if !ok {
		f.Close()
		return nil, false, err
	}
	return sync.OnceFunc(func() { f.Close() }), true, nil
}

func (db *DB) RunReadOnly(ctx context.Context, f func(tx.ReadOnlyTx) error) error {
	return db.run(ctx, false, func(v *view) error { return f(readTx{view: v}) })
}
func (db *DB) RunWritable(ctx context.Context, f func(tx.WritableTx) error) error {
	return db.run(ctx, true, func(v *view) error { return f(writeTx{view: v}) })
}

func (db *DB) run(ctx context.Context, write bool, fn func(*view) error) error {
	select {
	case db.gate <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-db.gate }()
	if db.poison != nil {
		return db.poison
	}
	mode := syscall.LOCK_SH
	if write {
		mode = syscall.LOCK_EX
	}
	if _, err := lock(ctx, db.file, mode, true); err != nil {
		return err
	}
	defer func() {
		if err := syscall.Flock(int(db.file.Fd()), syscall.LOCK_UN); err != nil {
			db.poison = err
		}
	}()
	if err := db.refresh(write); err != nil {
		return err
	}
	v := &view{db: db}
	defer func() { v.db = nil }()
	if write {
		v.staged = newBatch()
	}
	if err := fn(v); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !write || v.staged.empty() {
		return nil
	}
	return db.commit(v.staged)
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// The newline is the last byte of a transaction. A final partial line may
// have been interrupted and is never visible. Complete invalid lines fail closed.
func (db *DB) refresh(write bool) error {
	info, err := db.io.Stat()
	if err != nil {
		return err
	}
	if info.Size() < db.offset {
		return fmt.Errorf("%w: unexpected truncation", ErrCorrupt)
	}
	if info.Size() == db.offset {
		return nil
	}
	r := bufio.NewReaderSize(io.NewSectionReader(db.io, db.offset, info.Size()-db.offset), 64<<10)
	var line []byte
	for {
		piece, err := r.ReadSlice('\n')
		if len(line)+len(piece) > maxRecord {
			return fmt.Errorf("%w: record too large", ErrCorrupt)
		}
		line = append(line, piece...)
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(err, io.EOF) {
			if len(line) > 0 && write {
				return db.truncate()
			}
			return nil
		}
		if err != nil {
			return err
		}
		var stored frame
		var event record
		if json.Unmarshal(line, &stored) != nil || digest(stored.Body) != stored.SHA256 || json.Unmarshal(stored.Body, &event) != nil ||
			event.Version != version || event.Sequence != db.sequence+1 || event.Previous != db.chain || event.Changes.empty() {
			return fmt.Errorf("%w at offset %d", ErrCorrupt, db.offset)
		}
		db.apply(event.Changes)
		db.offset += int64(len(line))
		db.sequence = event.Sequence
		db.chain = stored.SHA256
		line = line[:0]
	}
}

func (db *DB) truncate() error {
	if err := db.io.Truncate(db.offset); err != nil {
		return err
	}
	return db.io.Sync()
}

func (db *DB) commit(b batch) error {
	event := record{Version: version, Sequence: db.sequence + 1, Previous: db.chain, Changes: b}
	body, err := json.Marshal(event)
	if err != nil {
		return err
	}
	check := digest(body)
	line, err := json.Marshal(frame{Body: body, SHA256: check})
	if err != nil {
		return err
	}
	line = append(line, '\n')
	if len(line) > maxRecord {
		return errors.New("transaction too large")
	}
	n, err := db.io.WriteAt(line, db.offset)
	if err == nil && n != len(line) {
		err = io.ErrShortWrite
	}
	if err == nil {
		err = db.io.Sync()
	}
	if err != nil {
		if rollback := db.truncate(); rollback != nil {
			db.poison = fmt.Errorf("commit outcome unknown, reopen the journal: %w", errors.Join(err, rollback))
			return db.poison
		}
		return err
	}
	db.sequence = event.Sequence
	db.offset += int64(len(line))
	db.chain = check
	db.apply(b)
	return nil
}
