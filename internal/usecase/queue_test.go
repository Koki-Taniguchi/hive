package usecase_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/queue"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func queueItems(t *testing.T, s *usecase.Service, ids ...string) {
	t.Helper()
	for _, id := range ids {
		result, err := s.Enqueue(t.Context(), follow(id), "S")
		if err != nil || result.Replayed || !result.Waiting || result.Key != id || result.Thread != "root" {
			t.Fatal(id, result, err)
		}
	}
}

func assertQueue(t *testing.T, s *usecase.Service, server string, paused bool, ids ...string) usecase.QueueView {
	t.Helper()
	v, err := s.Queue(t.Context(), "root", server)
	if err != nil || v.Thread != "root" || v.Paused != paused || len(v.Items) != len(ids) {
		t.Fatal(v, err, ids)
	}
	for i, item := range v.Items {
		if item.Key != ids[i] || item.Thread != "root" {
			t.Fatal(v)
		}
	}
	return v
}

func changeQueue(t *testing.T, s *usecase.Service, server, action, key, text string) {
	t.Helper()
	if err := s.ChangeQueue(t.Context(), "root", server, usecase.QueueChange{Action: action, Key: key, Text: text}); err != nil {
		t.Fatal(action, err)
	}
}

func runNext(t *testing.T, s *usecase.Service, server, key string) domain.Turn {
	t.Helper()
	result, err := s.RunNext(t.Context(), "root", server, agent.Hooks{})
	if err != nil || result.Turn.Key != key || result.Replayed {
		t.Fatal(key, result, err)
	}
	return result.Turn
}

func TestQueueOrderAcrossRestartsAndEdits(t *testing.T) {
	fixture := newStore(t)
	ctx := t.Context()
	var calls []agent.Request
	run := func(ctx context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
		calls = append(calls, r)
		return agent.Result{Session: "native-" + r.Key, Text: "reply-" + r.Key}, nil
	}
	s := open(t, fixture, run)
	send(t, s, first("root"))
	queueItems(t, s, "q1", "q2", "q3")
	if _, err := s.Send(ctx, follow("foreground"), agent.Hooks{}); err != usecase.ErrWaiting ||
		s.Clear(ctx, "root") != usecase.ErrWaiting || s.Configure(ctx, "root", "b", "") != usecase.ErrWaiting {
		t.Fatal("a pending turn was bypassed", err)
	}
	if o := send(t, s, first("root")); !o.Replayed {
		t.Fatal("replay should remain possible", o)
	}
	if _, err := s.Send(ctx, first("q1"), agent.Hooks{}); err != domain.ErrConflict {
		t.Fatal("key reused for a new thread", err)
	}
	if r, err := s.Enqueue(ctx, follow("q1"), "S"); err != nil || !r.Replayed || !r.Waiting || r.Paused {
		t.Fatal(r, err)
	}
	s = open(t, fixture, run)
	assertQueue(t, s, "new", true, "q1", "q2", "q3")
	runNext(t, s, "new", "")
	if r, err := s.Enqueue(ctx, follow("q4"), "new"); err != nil || !r.Paused {
		t.Fatal(r, err)
	}
	changeQueue(t, s, "new", "edit", "q1", "revised")
	if _, err := s.Enqueue(ctx, follow("q1"), "new"); err != domain.ErrConflict {
		t.Fatal("retry overwrote edited content", err)
	}
	changeQueue(t, s, "new", "cancel", "q2", "")
	if _, err := s.Enqueue(ctx, follow("q2"), "new"); err != domain.ErrConflict {
		t.Fatal("canceled request resurrected", err)
	}
	if _, err := s.Send(ctx, follow("q2"), agent.Hooks{}); err != domain.ErrConflict {
		t.Fatal("canceled request sent", err)
	}
	changeQueue(t, s, "new", "now", "q3", "")
	if view := assertQueue(t, s, "new", false, "q3", "q1", "q4"); !view.Once || view.Items[1].Text != "revised" {
		t.Fatal(view)
	}
	runNext(t, s, "new", "q3")
	runNext(t, s, "new", "")
	assertQueue(t, s, "new", true, "q1", "q4")
	changeQueue(t, s, "new", "resume", "", "")
	runNext(t, s, "new", "q1")
	changeQueue(t, s, "new", "pause", "", "")
	assertQueue(t, s, "new", true, "q4")
	changeQueue(t, s, "new", "resume", "", "")
	runNext(t, s, "new", "q4")
	if r, err := s.Enqueue(ctx, follow("q3"), "new"); err != nil || !r.Replayed || r.Waiting {
		t.Fatal(r, err)
	}
	changed := follow("q3")
	changed.ForceHandoff = true
	if _, err := s.Enqueue(ctx, changed, "new"); err != domain.ErrConflict {
		t.Fatal(err)
	}
	assertQueue(t, s, "new", false)
	if len(calls) != 4 || calls[1].ResumeID != "native-root" || calls[2].ResumeID != "native-q3" ||
		calls[2].Prompt != "revised" || calls[3].ResumeID != "native-q1" {
		t.Fatal(calls)
	}
}

func TestQueueRechecksHeadAndPayloadInsideReservation(t *testing.T) {
	for _, action := range []string{"edit", "pause", "now", "cancel"} {
		t.Run(action, func(t *testing.T) {
			fixture := newStore(t)
			calls := 0
			run := func(ctx context.Context, r agent.Request, _ agent.Hooks) (agent.Result, error) {
				calls++
				return agent.Result{Text: r.Prompt}, nil
			}
			s, other := open(t, fixture, run), open(t, fixture, run)
			send(t, s, first("root"))
			queueItems(t, s, "one", "two")
			s.Tx = &interleave{Runner: s.Tx, before: func() {
				key := "one"
				if action == "now" {
					key = "two"
				}
				changeQueue(t, other, "S", action, key, "edited")
			}}
			_, err := s.RunNext(t.Context(), "root", "S", agent.Hooks{Started: func(string, string) { t.Fatal("stale input admitted") }})
			if calls != 1 || !errors.Is(err, usecase.ErrQueueChanged) {
				t.Fatal(calls, err)
			}
			switch action {
			case "pause":
				runNext(t, s, "S", "")
				assertQueue(t, s, "S", true, "one", "two")
			case "edit":
				if got := runNext(t, s, "S", "one"); got.Reply.Text != "edited" {
					t.Fatal(got)
				}
			default:
				runNext(t, s, "S", "two")
			}
		})
	}
}

func TestQueueInputValidation(t *testing.T) {
	s := open(t, newStore(t), func(context.Context, agent.Request, agent.Hooks) (agent.Result, error) { return agent.Result{}, nil })
	ctx := t.Context()
	if _, err := s.Enqueue(ctx, follow("x"), ""); err != queue.ErrOwner {
		t.Fatal(err)
	}
	for _, req := range []usecase.Submit{first("x"), follow("x"), follow("bad key")} {
		if _, err := s.Enqueue(ctx, req, "S"); err == nil {
			t.Fatal(req)
		}
	}
	if _, err := s.Queue(ctx, "missing", "S"); err != domain.ErrMissing {
		t.Fatal(err)
	}
	if err := s.ChangeQueue(ctx, "missing", "S", usecase.QueueChange{Action: "pause"}); err != domain.ErrMissing {
		t.Fatal(err)
	}
	send(t, s, first("root"))
	bad := follow("q")
	bad.Provider = "missing"
	if _, err := s.Enqueue(ctx, bad, "S"); err == nil {
		t.Fatal(bad)
	}
	queueItems(t, s, "q")
	for _, c := range []usecase.QueueChange{
		{Action: "invalid"}, {Action: "edit", Key: "q", Text: " "},
		{Action: "cancel", Key: "missing"}, {Action: "now", Key: "else"},
		{Action: "now", Key: "q"}, {Action: "resume"},
	} {
		if err := s.ChangeQueue(ctx, "root", "", c); err == nil {
			t.Fatal(c)
		}
	}
	assertQueue(t, s, "S", false, "q")
}

func TestQueueUsesLatestCommittedHistory(t *testing.T) {
	var requests []agent.Request
	s := open(t, newStore(t), func(_ context.Context, r agent.Request, _ agent.Hooks) (agent.Result, error) {
		requests = append(requests, r)
		return agent.Result{Text: "reply-" + r.Key, Session: "id"}, nil
	})
	send(t, s, first("root"))
	queueItems(t, s, "one")
	next := follow("two")
	next.IncludeMemory, next.Provider, next.Model, next.HistoryBudget = true, "b", "other", 3000
	if _, err := s.Enqueue(t.Context(), next, "S"); err != nil {
		t.Fatal(err)
	}
	note := "latest memory"
	if err := s.EditNote(t.Context(), "/project", "rule", &note); err != nil {
		t.Fatal(err)
	}
	runNext(t, s, "S", "one")
	runNext(t, s, "S", "two")
	got := requests[2]
	if !strings.Contains(got.Context, note) || !strings.Contains(got.Context, "reply-one") ||
		got.Model != "other" || got.Prompt != "prompt-two" || got.ResumeID != "" {
		t.Fatal(got)
	}
}

func TestConcurrentQueueAdmissions(t *testing.T) {
	fixture := newStore(t)
	driver := func(context.Context, agent.Request, agent.Hooks) (agent.Result, error) { return agent.Result{}, nil }
	clients := []*usecase.Service{open(t, fixture, driver), open(t, fixture, driver)}
	send(t, clients[0], first("root"))
	var wg sync.WaitGroup
	const n = 16
	for i := range n * 2 {
		wg.Go(func() {
			key := fmt.Sprintf("k%d", i/2)
			if _, err := clients[i%2].Enqueue(t.Context(), follow(key), "S"); err != nil {
				t.Error(key, err)
			}
		})
	}
	wg.Wait()
	v, err := clients[0].Queue(t.Context(), "root", "S")
	if err != nil || len(v.Items) != n {
		t.Fatal(v, err)
	}
	for _, item := range v.Items {
		runNext(t, clients[1], "S", item.Key)
	}
	b, err := clients[0].Show(t.Context(), "root")
	if err != nil || len(b.Turns) != n+1 {
		t.Fatal(b, err)
	}
	keys := []string{}
	for _, turn := range b.Turns[1:] {
		keys = append(keys, turn.Key)
	}
	slices.Sort(keys)
	if len(slices.Compact(keys)) != n {
		t.Fatal(keys)
	}
}
