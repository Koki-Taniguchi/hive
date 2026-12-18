// Package repository declares the operations needed by the use cases.
// A single runner supplies the same transaction to every participating port.
package repository

import (
	"context"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/queue"
)

type Threads interface {
	Thread(context.Context, tx.ReadOnlyTx, string) (domain.Thread, bool, error)
	Threads(context.Context, tx.ReadOnlyTx) ([]domain.Thread, error)
	SaveThread(context.Context, tx.WritableTx, domain.Thread) error
}

type Conversation interface {
	Turn(context.Context, tx.ReadOnlyTx, string) (domain.Turn, bool, error)
	History(context.Context, tx.ReadOnlyTx, string) ([]domain.Turn, error)
	SaveTurn(context.Context, tx.WritableTx, domain.Turn) error
}

type Sessions interface {
	Session(context.Context, tx.ReadOnlyTx, string, policy.Target) (policy.Session, error)
	SaveSession(context.Context, tx.WritableTx, policy.Session) error
}

type Receipts interface {
	Receipt(context.Context, tx.ReadOnlyTx, string) (domain.Receipt, bool, error)
	InsertReceipt(context.Context, tx.WritableTx, domain.Receipt) error
}

type Outbox interface {
	Pending(context.Context, tx.ReadOnlyTx) ([]domain.Effect, error)
	FindEffect(context.Context, tx.ReadOnlyTx, string) (domain.Effect, bool, error)
	Reserve(context.Context, tx.WritableTx, domain.Effect) error
	Retire(context.Context, tx.WritableTx, domain.Effect) error
}

type Quotas interface {
	Quotas(context.Context, tx.ReadOnlyTx) ([]domain.QuotaSnapshot, error)
	SaveQuota(context.Context, tx.WritableTx, domain.QuotaSnapshot) error
}

type Memories interface {
	Memory(context.Context, tx.ReadOnlyTx, string) (domain.Memory, error)
	SaveMemory(context.Context, tx.WritableTx, domain.Memory) error
}

// Queues separates ordering metadata from prompt bodies. Both are changed
// within the same transaction as admission or cancellation.
type Queues interface {
	Queue(context.Context, tx.ReadOnlyTx, string) (queue.State, error)
	Queued(context.Context, tx.ReadOnlyTx, string) (domain.Submission, bool, error)
	SaveQueue(context.Context, tx.WritableTx, string, queue.State) error
	SaveQueued(context.Context, tx.WritableTx, domain.Submission) error
	RemoveQueued(context.Context, tx.WritableTx, domain.Effect) error
}
