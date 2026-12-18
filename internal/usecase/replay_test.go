package usecase_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/catalog"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/repository"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// The first read cannot see the receipt but the reservation transaction can.
type lateReceipt struct {
	repository.Receipts
	reads int
}

func (r *lateReceipt) Receipt(ctx context.Context, v tx.ReadOnlyTx, k string) (domain.Receipt, bool, error) {
	r.reads++
	if r.reads == 1 {
		return domain.Receipt{}, false, nil
	}
	return r.Receipts.Receipt(ctx, v, k)
}

func TestReceiptAtEitherReadSuppressesDispatch(t *testing.T) {
	s := idleService(t)
	calls := 0
	s.Agents = runFunc(func(context.Context, agent.Request, agent.Hooks) (agent.Result, error) {
		calls++
		return agent.Result{Text: "original"}, nil
	})
	c := follow("once")
	send(t, s, c)
	for _, when := range []string{"prepare", "submit"} {
		t.Run(when, func(t *testing.T) {
			retry := *s
			if when == "prepare" {
				retry.Locks = inject(s, "workspace", 1).Locks
			} else {
				retry.Receipts = &lateReceipt{Receipts: s.Receipts}
			}
			got, err := retry.Send(t.Context(), c, agent.Hooks{Started: func(string, string) { t.Fatal("replay started a provider") }})
			if err != nil || !got.Replayed || got.Turn.Key != c.Key || got.Turn.Reply.Text != "original" || calls != 1 {
				t.Fatal(got, err, calls)
			}
			if th := assertContext(t, s, "root", "once"); th.Head != 1 || th.Active != "" {
				t.Fatal(th)
			}
		})
	}
}

func TestReplayRequiresMatchingRequestAndThread(t *testing.T) {
	s := idleService(t)
	s.Agents = runFunc(func(context.Context, agent.Request, agent.Hooks) (agent.Result, error) { return agent.Result{}, nil })
	c := follow("once")
	saved := send(t, s, c).Turn
	for _, tc := range []struct {
		name        string
		found       bool
		key, thread string
	}{
		{"absent", false, "once", "root"},
		{"wrong_thread", true, "once", "other"},
		{"wrong_key", true, "other", "root"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := saved
			record.Key, record.At.Thread = tc.key, tc.thread
			retry := *s
			retry.Conversation = turnSnapshot{Conversation: s.Conversation, turn: record, found: tc.found}
			retry.Locks = inject(s, "workspace", 1).Locks
			got, err := retry.Send(t.Context(), c, agent.Hooks{})
			if err == nil || errors.Is(err, errStorage) || got.Replayed || got.Turn.Key != "" {
				t.Fatal(got, err)
			}
		})
	}
	if _, err := inject(s, "turn", 1).Send(t.Context(), c, agent.Hooks{}); !errors.Is(err, errStorage) {
		t.Fatal(err)
	}
}

func TestAdmissionStopsBeforeWorkspaceOnThreadConflict(t *testing.T) {
	for _, tc := range []struct {
		name    string
		request usecase.Submit
		want    error
	}{
		{"busy_lock", follow("req"), domain.ErrBusy},
		{"active", follow("req"), domain.ErrBusy},
		{"already_exists", first("root"), domain.ErrConflict},
		{"archived", follow("req"), catalog.ErrArchived},
		{"missing", usecase.Submit{Thread: "other", Key: "req", Text: "run"}, domain.ErrMissing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			s := idleService(t)
			th := assertContext(t, s, "root")
			switch tc.name {
			case "busy_lock":
				release, ok, err := s.Locks.TryThreadLock(ctx, "root")
				if err != nil || !ok {
					t.Fatal(err, ok)
				}
				defer release()
			case "active":
				th.Active = "pending"
				saveThread(t, s, th)
			case "archived":
				th.Layout.Section = catalog.Archived
				saveThread(t, s, th)
			}
			got, err := inject(s, "workspace", 1).Send(ctx, tc.request, agent.Hooks{})
			if !errors.Is(err, tc.want) || got.Turn.Key != "" || got.Replayed {
				t.Fatal(got, err)
			}
		})
	}
}

func TestStartedReportsCommittedReservationBeforeReply(t *testing.T) {
	s := idleService(t)
	th := assertContext(t, s, "root")
	th.Layout.Position = catalog.Position{Section: catalog.Settled, Pinned: true}
	th.LimitedBy = "earlier"
	saveThread(t, s, th)
	started := time.Date(2025, 6, 7, 10, 0, 0, 0, time.FixedZone("east", 9*60*60))
	s.Now = func() time.Time { return started }
	called := false
	c := follow("new")
	c.Permission = policy.Auto
	s.Agents = runFunc(func(context.Context, agent.Request, agent.Hooks) (agent.Result, error) {
		if !called {
			t.Fatal("provider ran before reservation was published")
		}
		return agent.Result{}, nil
	})
	got, err := s.Send(t.Context(), c, agent.Hooks{Started: func(id, key string) {
		if called || id != th.ID || key != c.Key {
			t.Fatal(called, id, key)
		}
		called = true
		v, err := s.Show(t.Context(), id)
		if err != nil || len(v.Turns) != 1 {
			t.Fatal(v, err)
		}
		running, turn := v.Thread, v.Turns[0]
		if running.Active != key || running.Head != 1 || running.Permission != policy.Auto || running.LimitedBy != "" || running.Layout.Section != catalog.Active || !running.Layout.Pinned || running.Updated != started.UTC() {
			t.Fatal(running)
		}
		if turn.Key != key || turn.Status != domain.Running || turn.Started != started.UTC() || turn.At.Permission != running.Permission {
			t.Fatal(turn)
		}
	}})
	if err != nil || !called || got.Turn.Started != started.UTC() || got.Turn.Status != domain.Completed {
		t.Fatal(got, err)
	}
}
