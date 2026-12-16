// Package tx defines opaque transaction capabilities. Only the storage adapter
// may unwrap them. A handle is valid only inside its synchronous callback.
package tx

import "context"

type ReadOnlyTx interface{ readOnly() }
type WritableTx interface {
	ReadOnlyTx
	writable()
}

// Adapters and test doubles embed the appropriate capability.
type ReadOnly struct{}

func (ReadOnly) readOnly() {}

type Writable struct{ ReadOnly }

func (Writable) writable() {}

// Runner owns commit and rollback. Callbacks must not do provider I/O or nest
// transactions. nil commits a write; errors and panics discard staged changes.
type Runner interface {
	RunReadOnly(context.Context, func(ReadOnlyTx) error) error
	RunWritable(context.Context, func(WritableTx) error) error
}

// Locker is independent of the short database transaction. Its lifetime is
// one provider invocation. Other processes can open unrelated sessions.
type Locker interface {
	TryThreadLock(ctx context.Context, thread string) (release func(), acquired bool, err error)
}
