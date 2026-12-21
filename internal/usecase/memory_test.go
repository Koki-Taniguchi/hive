package usecase_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

type forbiddenTx struct{ t *testing.T }

func (f forbiddenTx) RunReadOnly(context.Context, func(tx.ReadOnlyTx) error) error {
	f.t.Error("unexpected read transaction")
	return errStorage
}

func (f forbiddenTx) RunWritable(context.Context, func(tx.WritableTx) error) error {
	f.t.Error("unexpected write transaction")
	return errStorage
}

func TestInvalidMemoryScopeStopsBeforeOpeningTransaction(t *testing.T) {
	for _, tc := range []struct{ name, project string }{
		{"empty", ""}, {"relative", "relative"}, {"dot", "/project/."},
		{"parent", "/project/../same"}, {"reserved", "@other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := usecase.Service{Tx: forbiddenTx{t}}
			project := tc.project
			if _, err := s.Notes(t.Context(), project); err == nil {
				t.Fatal("read invalid scope")
			}
			value := "test"
			if err := s.EditNote(t.Context(), project, "note", &value); err == nil {
				t.Fatal("wrote invalid scope")
			}
			if err := s.SetAutomatic(t.Context(), project, true); err == nil {
				t.Fatal("enabled automatic memory for invalid scope")
			}
		})
	}
}

func TestSeparateMemoryScopesAndResume(t *testing.T) {
	ctx := t.Context()
	var req agent.Request
	f := runFunc(func(_ context.Context, r agent.Request, _ agent.Hooks) (agent.Result, error) {
		req = r
		return agent.Result{Text: "OK", Session: "native"}, nil
	})
	fixture := newStore(t)
	s := open(t, fixture, f)
	more := open(t, fixture, f)
	project, global := "project-only", "global-only"
	for dir, v := range map[string]string{"/project": project, domain.GlobalMemory: global} {
		if err := s.EditNote(ctx, dir, "rule", &v); err != nil {
			t.Fatal(err)
		}
	}
	a := first("a")
	a.IncludeMemory = true
	send(t, s, a)
	if strings.Contains(req.Context, global) || !strings.Contains(req.Context, project) {
		t.Fatal(req)
	}
	b := usecase.Submit{Thread: "a", Key: "b", Text: "hi", IncludeGlobal: true}
	if send(t, s, b).Turn.Route != policy.Handoff || !strings.Contains(req.Context, global) || strings.Contains(req.Context, project) {
		t.Fatal(req)
	}
	b.Key = "c"
	if send(t, s, b).Turn.Route != policy.Resume || req.Context != "" {
		t.Fatal(req)
	}
	b.Key, b.IncludeMemory = "d", true
	if send(t, s, b).Turn.Route != policy.Handoff || !strings.Contains(req.Context, "global_notes") || !strings.Contains(req.Context, "project_notes") {
		t.Fatal(req)
	}
	next := "new-global"
	b.Key = "e"
	s.Tx = &interleave{Runner: s.Tx, before: func() {
		if err := more.EditNote(ctx, domain.GlobalMemory, "rule", &next); err != nil {
			t.Fatal(err)
		}
	}}
	if _, err := s.Send(ctx, b, agent.Hooks{}); !errors.Is(err, usecase.ErrChanged) {
		t.Fatal(err)
	}
	if send(t, s, b).Turn.Route != policy.Handoff || !strings.Contains(req.Context, next) || strings.Contains(req.Context, global) {
		t.Fatal(req)
	}
	b.Key, b.IncludeGlobal, b.IncludeMemory = "f", false, false
	if send(t, s, b).Turn.Route != policy.Handoff || strings.Contains(req.Context, "notes") {
		t.Fatal(req)
	}
	b.Key, b.IncludeGlobal = "g", true
	for _, n := range []int{1, 2} {
		if _, err := inject(more, "memory", n).Send(ctx, b, agent.Hooks{}); !errors.Is(err, errStorage) {
			t.Fatal(n, err)
		}
	}
}

func TestMemoryCompareAndSwapAndUndoAcrossOpen(t *testing.T) {
	ctx := t.Context()
	fixture := newStore(t)
	s, other := open(t, fixture, nil), open(t, fixture, nil)
	var rev uint64
	text := "private"
	if err := s.ChangeNote(ctx, domain.GlobalMemory, "one", &text, &rev, false); err != nil {
		t.Fatal(err)
	}
	if err := other.ChangeNote(ctx, domain.GlobalMemory, "one", nil, &rev, false); !errors.Is(err, domain.ErrMemoryChanged) {
		t.Fatal(err)
	}
	if err := other.EditNote(ctx, domain.GlobalMemory, "one", nil); err != nil {
		t.Fatal(err)
	}
	got, err := s.Notes(ctx, domain.GlobalMemory)
	if err != nil || len(got.Notes) != 0 || got.Previous.Value != "" || got.Revision != 2 {
		t.Fatal(got, err)
	}
	if err := open(t, fixture, nil).ChangeNote(ctx, domain.GlobalMemory, "", nil, &got.Revision, true); err != nil {
		t.Fatal(err)
	}
	got, err = other.ReadNotes(ctx, domain.GlobalMemory, "one", "PRIV")
	if err != nil || got.Notes["one"] != text || got.Revision != 3 || got.Authors["one"].At.Unix() != 7 {
		t.Fatal(got, err)
	}
	if _, err := inject(s, "memory", 1).Notes(ctx, domain.GlobalMemory); !errors.Is(err, errStorage) {
		t.Fatal(err)
	}
}

func TestSetAutomaticPersistsExplicitDisable(t *testing.T) {
	ctx := t.Context()
	fixture := newStore(t)
	s := open(t, fixture, nil)
	if err := s.SetAutomatic(ctx, "/project", false); err != nil {
		t.Fatal(err)
	}
	m, err := s.Notes(ctx, "/project")
	if err != nil || m.AutoSince != 0 || !m.AutoDisabled || m.Revision != 1 {
		t.Fatalf("after opt-out on fresh project: got %+v err=%v", m, err)
	}
	// Repeat disable is idempotent and does not bump revision.
	if err := s.SetAutomatic(ctx, "/project", false); err != nil {
		t.Fatal(err)
	}
	m, err = s.Notes(ctx, "/project")
	if err != nil || m.Revision != 1 || !m.AutoDisabled {
		t.Fatalf("repeat opt-out bumped revision: %+v err=%v", m, err)
	}
	// Re-enabling clears AutoDisabled and enables AutoSince.
	if err := s.SetAutomatic(ctx, "/project", true); err != nil {
		t.Fatal(err)
	}
	m, err = s.Notes(ctx, "/project")
	if err != nil || m.AutoSince != 2 || m.AutoDisabled || m.Revision != 2 {
		t.Fatalf("re-enable failed: %+v err=%v", m, err)
	}
}
