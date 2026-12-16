// Package repository declares the operations needed by the use cases.
// A single runner supplies the same transaction to every participating port.
package repository

import (
	"context"

	"hive/internal/domain"
	"hive/internal/domain/tx"
	"hive/internal/policy"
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

type Memories interface {
	Memory(context.Context, tx.ReadOnlyTx, string) (domain.Memory, error)
	SaveMemory(context.Context, tx.WritableTx, domain.Memory) error
}
