package usecase_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/repository"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/teststore"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// A read transaction can fail after the repository returned a complete
// record (for example if the request was canceled at the boundary).
type failedRead struct {
	tx.Runner
	failed bool
}

func (f *failedRead) RunReadOnly(ctx context.Context, fn func(tx.ReadOnlyTx) error) error {
	if err := f.Runner.RunReadOnly(ctx, fn); err != nil {
		return err
	}
	if f.failed {
		return nil
	}
	f.failed = true
	return errStorage
}

// Override just one read. The rest of the transaction keeps its real
// behavior, including rollback and the independent write checks.
type turnSnapshot struct {
	repository.Conversation
	turn  domain.Turn
	found bool
}

func (r turnSnapshot) Turn(context.Context, tx.ReadOnlyTx, string) (domain.Turn, bool, error) {
	return r.turn, r.found, nil
}

// Inject errors at a port. Both backends retain their own commit and rollback logic.
type faultStore struct {
	teststore.DB
	method string
	count  int
}

func inject(s *usecase.Service, method string, n int) *usecase.Service {
	v := *s
	f := &faultStore{DB: s.Tx.(teststore.DB), method: method, count: n}
	v.Threads = f
	v.Conversation = f
	v.Sessions = f
	v.Receipts = f
	v.Memories = f
	v.Quotas = f
	v.Outbox = f
	v.Queues = f
	v.Locks = f
	return &v
}
func (f *faultStore) fail(name string) bool {
	if f.method != name {
		return false
	}
	f.count--
	return f.count == 0
}
func (f *faultStore) TryThreadLock(ctx context.Context, id string) (func(), bool, error) {
	if f.fail("lock") {
		return nil, false, errStorage
	}
	return f.DB.TryThreadLock(ctx, id)
}
func (f *faultStore) TryWorkspace(ctx context.Context, dir string, exclusive bool) (func(), bool, error) {
	if f.fail("workspace") {
		return nil, false, errStorage
	}
	return f.DB.TryWorkspace(ctx, dir, exclusive)
}
func (f *faultStore) TryUseProvider(ctx context.Context, id string) (func(), bool, error) {
	if f.fail("use") {
		return nil, false, errStorage
	}
	if f.fail("upgrade") {
		return nil, false, nil
	}
	return f.DB.TryUseProvider(ctx, id)
}
func (f *faultStore) Receipt(ctx context.Context, r tx.ReadOnlyTx, k string) (domain.Receipt, bool, error) {
	if f.fail("receipt") {
		return domain.Receipt{}, false, errStorage
	}
	return f.DB.Receipt(ctx, r, k)
}
func (f *faultStore) Thread(ctx context.Context, r tx.ReadOnlyTx, k string) (domain.Thread, bool, error) {
	if f.fail("thread") {
		return domain.Thread{}, false, errStorage
	}
	x, ok, err := f.DB.Thread(ctx, r, k)
	if f.fail("missingThread") {
		return x, false, err
	}
	if f.fail("stale") {
		x.Head++
	}
	return x, ok, err
}
func (f *faultStore) Threads(ctx context.Context, r tx.ReadOnlyTx) ([]domain.Thread, error) {
	if f.fail("threads") {
		return nil, errStorage
	}
	return f.DB.Threads(ctx, r)
}
func (f *faultStore) Turn(ctx context.Context, r tx.ReadOnlyTx, k string) (domain.Turn, bool, error) {
	if f.fail("turn") {
		return domain.Turn{}, false, errStorage
	}
	if f.fail("missing") {
		return domain.Turn{}, false, nil
	}
	return f.DB.Turn(ctx, r, k)
}
func (f *faultStore) History(ctx context.Context, r tx.ReadOnlyTx, id string) ([]domain.Turn, error) {
	if f.fail("history") {
		return nil, errStorage
	}
	return f.DB.History(ctx, r, id)
}
func (f *faultStore) Memory(ctx context.Context, r tx.ReadOnlyTx, k string) (domain.Memory, error) {
	if f.fail("memory") {
		return domain.Memory{}, errStorage
	}
	return f.DB.Memory(ctx, r, k)
}
func (f *faultStore) Session(ctx context.Context, r tx.ReadOnlyTx, id string, target policy.Target) (policy.Session, error) {
	if f.fail("session") {
		return policy.Session{}, errStorage
	}
	return f.DB.Session(ctx, r, id, target)
}
func (f *faultStore) FindEffect(ctx context.Context, r tx.ReadOnlyTx, id string) (domain.Effect, bool, error) {
	if f.fail("find") {
		return domain.Effect{}, false, errStorage
	}
	if f.fail("retired") {
		return domain.Effect{}, false, nil
	}
	return f.DB.FindEffect(ctx, r, id)
}
func (f *faultStore) Pending(ctx context.Context, r tx.ReadOnlyTx) ([]domain.Effect, error) {
	if f.fail("pending") {
		return nil, errStorage
	}
	return f.DB.Pending(ctx, r)
}
func (f *faultStore) Retire(ctx context.Context, w tx.WritableTx, v domain.Effect) error {
	if f.fail("retire") {
		return errStorage
	}
	return f.DB.Retire(ctx, w, v)
}
func (f *faultStore) SaveThread(ctx context.Context, w tx.WritableTx, v domain.Thread) error {
	if f.fail("saveThread") {
		return errStorage
	}
	return f.DB.SaveThread(ctx, w, v)
}
func (f *faultStore) SaveTurn(ctx context.Context, w tx.WritableTx, v domain.Turn) error {
	if f.fail("saveTurn") {
		return errStorage
	}
	return f.DB.SaveTurn(ctx, w, v)
}
func (f *faultStore) InsertReceipt(ctx context.Context, w tx.WritableTx, v domain.Receipt) error {
	if f.fail("insert") {
		return errStorage
	}
	return f.DB.InsertReceipt(ctx, w, v)
}

func TestAdmissionAbortsOnRepositoryFailure(t *testing.T) {
	ctx := t.Context()
	calls := 0
	s := open(t, newStore(t), func(context.Context, agent.Request, agent.Hooks) (agent.Result, error) {
		calls++
		return agent.Result{Session: "s"}, nil
	})
	send(t, s, first("begun"))
	follow := usecase.Submit{Key: "retry", Thread: "begun", Provider: "b", Text: "next", IncludeMemory: true}
	for _, tc := range []struct {
		name  string
		times int
	}{
		{"lock", 1}, {"use", 1}, {"receipt", 1}, {"receipt", 2}, {"thread", 1}, {"thread", 2}, {"find", 1}, {"memory", 1}, {"memory", 2}, {"session", 1}, {"history", 1}, {"saveThread", 1}, {"saveTurn", 1}, {"insert", 1},
	} {
		t.Run(fmt.Sprintf("%s-%d", tc.name, tc.times), func(t *testing.T) {
			service := inject(s, tc.name, tc.times)
			_, err := service.Send(ctx, follow, agent.Hooks{})
			if !errors.Is(err, errStorage) || calls != 1 {
				t.Fatal(err, calls)
			}
			line, err := s.Show(ctx, follow.Thread)
			if err != nil || len(line.Turns) != 1 || line.Thread.Active != "" || line.Thread.Head != 1 {
				t.Fatal(line, err)
			}
		})
	}
	for _, name := range []string{"turn", "missing"} {
		if _, err := inject(s, name, 1).Send(ctx, first("begun"), agent.Hooks{}); err == nil {
			t.Fatal(name)
		}
	}
	if _, err := inject(s, "upgrade", 1).Send(ctx, follow, agent.Hooks{}); err == nil || !strings.Contains(err.Error(), "being upgraded") {
		t.Fatal(err)
	}
	if o := send(t, s, follow); o.Replayed || calls != 2 {
		t.Fatal(o, calls)
	}
}

func TestCompletionErrorsPreserveReservation(t *testing.T) {
	ctx := t.Context()
	for _, tc := range []struct {
		name string
		at   int
		want error
	}{
		{"thread", 3, errStorage}, {"stale", 3, domain.ErrStale}, {"missingThread", 3, domain.ErrStale}, {"saveThread", 2, errStorage}, {"saveTurn", 2, errStorage}, {"retire", 1, errStorage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls int
			s := open(t, newStore(t), func(context.Context, agent.Request, agent.Hooks) (agent.Result, error) {
				calls++
				return agent.Result{Session: "s", Text: "finished"}, nil
			})
			// The diagnostic must retain the request ID even if the final
			// transaction failed before it could construct a completion.
			if _, err := inject(s, tc.name, tc.at).Send(ctx, first("id"), agent.Hooks{}); !errors.Is(err, tc.want) || !strings.Contains(err.Error(), "turn id;") {
				t.Fatal(err)
			}
			line, err := s.Show(ctx, "id")
			if err != nil || line.Thread.Active != "id" || line.Turns[0].Status != domain.Running || line.Turns[0].Reply.Session != "" {
				t.Fatal(line, err)
			}
			if _, err := s.Send(ctx, usecase.Submit{Key: "other", Thread: "id", Text: "busy"}, agent.Hooks{}); !errors.Is(err, domain.ErrBusy) {
				t.Fatal(err)
			}
			if u, err := s.Usage(ctx, "id"); err != nil || len(u) != 0 {
				t.Fatal(u, err)
			}
			for _, name := range []string{"pending", "lock", "find", "turn", "missing"} {
				if err := inject(s, name, 1).Recover(ctx); err == nil {
					t.Fatal(name)
				}
			}
			if err := inject(s, "retired", 1).Recover(ctx); err != nil {
				t.Fatal(err)
			}
			if err := s.Recover(ctx); err != nil {
				t.Fatal(err)
			}
			o := send(t, s, first("id"))
			if !o.Replayed || o.Turn.Status != domain.Interrupted || calls != 1 {
				t.Fatal(o, calls)
			}
		})
	}
}

func TestQueryAndEditErrors(t *testing.T) {
	ctx := t.Context()
	s := open(t, newStore(t), func(context.Context, agent.Request, agent.Hooks) (agent.Result, error) { return agent.Result{}, nil })
	send(t, s, first("id"))
	for _, name := range []string{"threads", "history"} {
		if _, err := inject(s, name, 1).Usage(ctx, ""); !errors.Is(err, errStorage) {
			t.Fatal(name, err)
		}
	}
	if _, err := inject(s, "thread", 1).Show(ctx, "id"); !errors.Is(err, errStorage) {
		t.Fatal(err)
	}
	for _, name := range []string{"thread", "find"} {
		if err := inject(s, name, 1).Clear(ctx, "id"); !errors.Is(err, errStorage) {
			t.Fatal(err)
		}
	}
	for _, err := range []error{
		s.Clear(ctx, "?"), s.Clear(ctx, "missing"), s.Configure(ctx, "id", "", ""), s.Configure(ctx, "id", "a", "--flag"), s.Configure(ctx, "id", "missing", ""),
	} {
		if err == nil {
			t.Fatal("accepted invalid edit")
		}
	}
	text := "hello"
	if err := s.EditNote(ctx, "/project", "name", &text); err != nil {
		t.Fatal(err)
	}
	if m, err := s.Notes(ctx, "/project"); err != nil || m.Revision != 1 || m.Notes["name"] != text {
		t.Fatal(m, err)
	}
	if err := inject(s, "memory", 1).EditNote(ctx, "/project", "name", nil); !errors.Is(err, errStorage) {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "  ", strings.Repeat("x", domain.ProjectMemoryLimit)} {
		if err := s.EditNote(ctx, "/project", "name", &bad); err == nil {
			t.Fatal("invalid note accepted")
		}
	}
	if s.EditNote(ctx, "/project", "missing", nil) == nil || s.EditNote(ctx, "relative", "name", &text) == nil {
		t.Fatal("invalid note operation")
	}
	if m, err := s.Notes(ctx, "/project"); err != nil || m.Revision != 1 || m.Notes["name"] != text {
		t.Fatal(m, err)
	}
}
