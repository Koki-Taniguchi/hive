package usecase_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/catalog"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func organize(t *testing.T, s *usecase.Service, id, action, value string) {
	t.Helper()
	if err := s.Organize(t.Context(), id, usecase.ThreadChange{Action: action, Value: value}); err != nil {
		t.Fatal(id, action, err)
	}
}

func assertFind(t *testing.T, s *usecase.Service, q catalog.Query, ids ...string) []domain.Thread {
	t.Helper()
	rows, err := s.Find(t.Context(), q)
	var got []string
	for _, thread := range rows {
		got = append(got, thread.ID)
	}
	if err != nil || !slices.Equal(got, ids) {
		t.Fatal(q, got, ids, err)
	}
	return rows
}

func TestCatalogAcrossClients(t *testing.T) {
	ctx := t.Context()
	fixture := newStore(t)
	run := func(ctx context.Context, q agent.Request, h agent.Hooks) (agent.Result, error) {
		return agent.Result{Text: "ANSWER-" + q.Key, Session: "native-" + q.Key}, nil
	}
	a, b := open(t, fixture, run), open(t, fixture, run)
	now := time.Unix(200, 0)
	a.Now = func() time.Time { return now }
	b.Now = a.Now
	send(t, a, first("root"))
	now = now.Add(time.Second)
	second := first("other")
	second.Project = "/another"
	send(t, b, second)
	rows := assertFind(t, a, catalog.Query{}, "other", "root")
	if rows[1].Title != "alpha" {
		t.Fatal(rows)
	}
	organize(t, a, "root", "pin", "")
	organize(t, a, "root", "rename", "  暗号 化  ")
	assertFind(t, b, catalog.Query{}, "root", "other")
	assertFind(t, b, catalog.Query{State: "pinned", Project: "/project", Text: "暗号 化", Exact: true}, "root")
	assertFind(t, b, catalog.Query{Text: "answer-ROOT"}, "root")
	assertFind(t, b, catalog.Query{Text: "answer-ROOT", Exact: true})
	assertFind(t, b, catalog.Query{Text: "alpha", Exact: true}, "root", "other")
	organize(t, b, "root", "retitle", "")
	if v := assertFind(t, a, catalog.Query{State: "pinned"}, "root"); v[0].Title != "alpha" {
		t.Fatal(v)
	}
	organize(t, b, "root", "unpin", "")
	organize(t, a, "root", "undo-state", "")
	organize(t, b, "root", "settle", "")
	assertFind(t, a, catalog.Query{}, "other")
	assertFind(t, a, catalog.Query{State: "settled"}, "root")
	assertFind(t, a, catalog.Query{Text: "answer-root"}, "root")
	o := send(t, a, follow("new"))
	if o.Turn.Route != "resume" {
		t.Fatal("metadata broke session", o)
	}
	assertFind(t, b, catalog.Query{}, "root", "other")
	organize(t, a, "root", "snooze", "10m")
	assertFind(t, b, catalog.Query{State: "snoozed"}, "root")
	assertFind(t, b, catalog.Query{}, "other")
	now = now.Add(5 * time.Second)
	if err := b.Organize(ctx, "root", usecase.ThreadChange{Action: "undo-state"}); err != catalog.ErrUndo {
		t.Fatal(err)
	}
	now = now.Add(10*time.Minute - 5*time.Second)
	assertFind(t, a, catalog.Query{}, "root", "other")
	if status, err := a.Status(ctx, "root", ""); err != nil || status.Thread.Layout.Section != catalog.Active {
		t.Fatal(status, err)
	}
	organize(t, b, "root", "archive", "")
	assertFind(t, a, catalog.Query{}, "other")
	assertFind(t, a, catalog.Query{State: "all"}, "root", "other")
	assertFind(t, a, catalog.Query{State: "archived"}, "root")
	assertFind(t, a, catalog.Query{Text: "root", State: "all"})
	if _, err := a.Send(ctx, follow("blocked"), agent.Hooks{}); err != catalog.ErrArchived {
		t.Fatal(err)
	}
	if _, err := a.Enqueue(ctx, follow("blocked"), "S"); err != catalog.ErrArchived {
		t.Fatal(err)
	}
	if err := a.Clear(ctx, "root"); err != catalog.ErrArchived {
		t.Fatal(err)
	}
	if replay := send(t, a, follow("new")); !replay.Replayed {
		t.Fatal(replay)
	}
	organize(t, b, "root", "restore", "")
	organize(t, b, "root", "snooze", "forever")
	if _, err := inject(a, "saveThread", 1).Enqueue(ctx, follow("q"), "S"); !errors.Is(err, errStorage) {
		t.Fatal(err)
	}
	assertQueue(t, b, "S", false)
	queueItems(t, a, "q")
	assertFind(t, b, catalog.Query{}, "root", "other")
	for _, op := range []string{"archive", "settle"} {
		if err := b.Organize(ctx, "root", usecase.ThreadChange{Action: op}); err != catalog.ErrInUse {
			t.Fatal(op, err)
		}
	}
	runNext(t, b, "S", "q")
	organize(t, b, "root", "archive", "")
	organize(t, a, "root", "undo-state", "")
	assertFind(t, b, catalog.Query{State: "active"}, "root", "other")
}

func TestLayoutDuringLiveTurn(t *testing.T) {
	fixture := newStore(t)
	var peer *usecase.Service
	run := func(ctx context.Context, q agent.Request, h agent.Hooks) (agent.Result, error) {
		for _, a := range []string{"archive", "settle"} {
			if err := peer.Organize(ctx, "root", usecase.ThreadChange{Action: a}); err != catalog.ErrInUse {
				t.Fatal(a, err)
			}
		}
		organize(t, peer, "root", "snooze", "forever")
		organize(t, peer, "root", "rename", "custom")
		organize(t, peer, "root", "pin", "")
		assertFind(t, peer, catalog.Query{})
		assertFind(t, peer, catalog.Query{State: "running"}, "root")
		return agent.Result{Text: "wake up"}, nil
	}
	s := open(t, fixture, run)
	peer = open(t, fixture, run)
	send(t, s, first("root"))
	view := assertFind(t, peer, catalog.Query{}, "root")
	if view[0].Title != "custom" || !view[0].Layout.Pinned || view[0].Layout.Section != catalog.Active {
		t.Fatal(view)
	}
}

func TestTemporaryRunNeverEntersTheThreadList(t *testing.T) {
	fixture := newStore(t)
	var peer *usecase.Service
	var fail error
	run := func(ctx context.Context, q agent.Request, h agent.Hooks) (agent.Result, error) {
		assertFind(t, peer, catalog.Query{})
		assertFind(t, peer, catalog.Query{State: "running"}, q.Key)
		if !q.ReadOnly || !q.Ephemeral || q.Permission != "" {
			t.Error("a temporary run can change the workspace", q.ReadOnly, q.Ephemeral, q.Permission)
		}
		return agent.Result{Text: "summary"}, fail
	}
	s := open(t, fixture, run)
	peer = open(t, fixture, run)
	for key, want := range map[string]domain.Status{"done": domain.Completed, "stopped": domain.Interrupted} {
		fail = nil
		if want == domain.Interrupted {
			fail = context.Canceled
		}
		c := first(key)
		c.Temporary = true
		c.Provider, c.Permission = "claude", policy.AcceptEdits
		if o := send(t, s, c); o.Turn.Status != want {
			t.Fatal(key, o.Turn.Status)
		}
		assertFind(t, peer, catalog.Query{})
		if _, err := s.Send(t.Context(), usecase.Submit{Key: key + "-next", Thread: key, Text: "more"}, agent.Hooks{}); err != catalog.ErrArchived {
			t.Fatal(key, err)
		}
	}
	organize(t, s, "done", "restore", "")
	assertFind(t, peer, catalog.Query{}, "done")
}

func TestCatalogInvalidRequestsAndStorageErrors(t *testing.T) {
	ctx := t.Context()
	s := open(t, newStore(t), func(context.Context, agent.Request, agent.Hooks) (agent.Result, error) { return agent.Result{}, nil })
	send(t, s, first("root"))
	for _, id := range []string{"bad key", "missing"} {
		if err := s.Organize(ctx, id, usecase.ThreadChange{Action: "pin"}); err == nil {
			t.Fatal(id)
		}
	}
	for _, action := range []string{"rename", "snooze", "bad"} {
		if err := s.Organize(ctx, "root", usecase.ThreadChange{Action: action}); err == nil {
			t.Fatal(action)
		}
	}
	for _, q := range []catalog.Query{{State: "no"}, {Project: "relative"}} {
		if _, err := s.Find(ctx, q); err == nil {
			t.Fatal(q)
		}
	}
	for _, method := range []string{"thread", "queue", "history", "saveThread"} {
		action := "pin"
		if method == "history" {
			action = "retitle"
		}
		if err := inject(s, method, 1).Organize(ctx, "root", usecase.ThreadChange{Action: action}); !errors.Is(err, errStorage) {
			t.Fatal(method, err)
		}
	}
	for _, method := range []string{"threads", "history"} {
		if _, err := inject(s, method, 1).Find(ctx, catalog.Query{Text: "body"}); !errors.Is(err, errStorage) {
			t.Fatal(method, err)
		}
	}
	assertFind(t, inject(s, "history", 1), catalog.Query{}, "root")
}
