package usecase_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/catalog"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

type cancelAfterRead struct {
	tx.Runner
	cancel context.CancelFunc
}

func (r cancelAfterRead) RunReadOnly(ctx context.Context, read func(tx.ReadOnlyTx) error) error {
	err := r.Runner.RunReadOnly(ctx, read)
	r.cancel()
	return err
}

func TestFindCanceledAfterSnapshotReturnsNoPartialPage(t *testing.T) {
	s := idleService(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s.Tx = cancelAfterRead{Runner: s.Tx, cancel: cancel}
	if rows, err := s.Find(ctx, catalog.Query{}); !errors.Is(err, context.Canceled) || rows != nil {
		t.Fatal(rows, err)
	}
}

func TestFindIncludesFollowUpInstructionsAndFiltersRunning(t *testing.T) {
	s := idleService(t)
	saveThread(t, s, domain.Thread{ID: "busy", Active: "in-progress", Project: "/project", Epoch: 1})
	th := assertContext(t, s, "root")
	th.Head = 1
	saveThread(t, s, th)
	ctx := t.Context()
	v := domain.Turn{Key: "finished", At: policy.Anchor{Thread: "root", Project: "/project", Epoch: 1}, Status: domain.Completed,
		Steers: []domain.Steer{{Text: "first", Delivery: agent.Accepted}, {Text: "追加の依頼", Delivery: agent.Queued}}}
	if err := s.Tx.RunWritable(ctx, func(w tx.WritableTx) error { return s.Conversation.SaveTurn(ctx, w, v) }); err != nil {
		t.Fatal(err)
	}
	assertFind(t, s, catalog.Query{Text: "追加の依頼"}, "root")
	assertFind(t, s, catalog.Query{State: "running"}, "busy")
	assertFind(t, s, catalog.Query{State: "running", Text: "追加の依頼"})
}

func TestOrganizeUsesAValidNonemptyThread(t *testing.T) {
	s := idleService(t)
	ctx := t.Context()
	pin := usecase.ThreadChange{Action: "pin"}
	if err := inject(s, "thread", 1).Organize(ctx, "invalid/key", pin); err == nil || errors.Is(err, errStorage) {
		t.Fatal(err)
	}
	if err := inject(s, "missingThread", 1).Organize(ctx, "root", pin); !errors.Is(err, domain.ErrMissing) {
		t.Fatal(err)
	}
	if err := s.Organize(ctx, "root", usecase.ThreadChange{Action: "retitle"}); err == nil {
		t.Fatal("invented title")
	}
	if got := assertContext(t, s, "root"); got.Title != "" || got.Layout.Pinned {
		t.Fatal(got)
	}
	organize(t, s, "root", "pin", "reset")
}

func TestSnoozeRejectsExpiredLimitBeforeReadingTheQueue(t *testing.T) {
	s := idleService(t)
	th := assertContext(t, s, "root")
	th.Head, th.LimitedBy = 1, "last"
	saveThread(t, s, th)
	turn := domain.Turn{Key: "last", At: th.Anchor(th.Target, 0), Status: domain.Failed}
	turn.At.Head = 0
	for _, at := range []time.Time{s.Now().Add(-time.Second), s.Now()} {
		turn.Reply.Usage.Limit = &agent.StopLimit{Kind: agent.UsageLimit, Windows: []agent.LimitWindow{{ResetsAt: &at}}}
		runner := inject(s, "queue", 1)
		runner.Conversation = turnSnapshot{Conversation: s.Conversation, turn: turn, found: true}
		err := runner.Organize(t.Context(), "root", usecase.ThreadChange{Action: "snooze", Value: "reset"})
		if err == nil || errors.Is(err, errStorage) {
			t.Fatal(at, err)
		}
	}
}
