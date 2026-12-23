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

func TestCompactAndInheritVisibleHistory(t *testing.T) {
	ctx, fixture := t.Context(), newStore(t)
	var s *usecase.Service
	var last agent.Request
	count := 0
	run := func(ctx context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
		count++
		last = r
		if r.Key == "root" {
			if _, err := s.Compact(ctx, r.Key); !errors.Is(err, domain.ErrBusy) {
				t.Fatal("compacted live turn", err)
			}
		}
		return agent.Result{Text: "reply-" + r.Key, Session: "old-id"}, nil
	}
	s = open(t, fixture, run)
	send(t, s, first("root"))
	old := follow("older")
	old.Text = strings.Repeat("oldbody", 3000)
	send(t, s, old)
	send(t, s, follow("third"))
	for _, method := range []string{"history", "saveThread"} {
		if n, err := inject(s, method, 1).Compact(ctx, "root"); !errors.Is(err, errStorage) || n != 0 {
			t.Fatal(n, err)
		}
	}
	before, err := s.Context(ctx, "root")
	if err != nil || before.Thread.CompactedThrough != "" {
		t.Fatal(err)
	}
	for range 2 {
		if n, err := s.Compact(ctx, "root"); err != nil || n != 3 || count != 3 {
			t.Fatal(n, err, count)
		}
	}
	s = open(t, fixture, run)
	if !send(t, s, old).Replayed || count != 3 {
		t.Fatal("resubmission")
	}
	v := send(t, s, follow("four"))
	if v.Turn.Compacted != 3 || v.Turn.Omitted != 1 || v.Turn.Unsummarized != 0 || last.ResumeID != "" || v.Turn.Route != policy.Handoff || !strings.Contains(last.Context, "alpha") || !strings.Contains(last.Context, "reply-third") || strings.Contains(last.Context, "oldbody") {
		t.Fatal(v, last.Context)
	}
	for _, tt := range []struct {
		key, at string
		clear   bool
		want    int
	}{
		{"fork", "", false, 3}, {"earlier", "root", false, 0}, {"same", "third", false, 3}, {"new", "", true, 0},
	} {
		o := send(t, s, usecase.Submit{Key: tt.key, Parent: "root", AtTurn: tt.at, Text: "child", WorkspaceOnly: tt.clear})
		if o.Turn.Compacted != tt.want || strings.Contains(last.Context, `"earlier"`) != (tt.want > 0) || strings.Contains(last.Context, "alpha") == tt.clear {
			t.Fatal(tt, o, last.Context)
		}
	}
	queueItems(t, s, "wait")
	if n, err := s.Compact(ctx, "root"); !errors.Is(err, usecase.ErrWaiting) || n != 0 {
		t.Fatal(err)
	}
	if v := runNext(t, s, "S", "wait"); v.Compacted != 3 || !strings.Contains(last.Context, "reply-four") {
		t.Fatal(v)
	}
	got, err := s.Context(ctx, "root")
	if err != nil || got.Thread.CompactedThrough != "third" || len(got.Turns) != 5 || got.Turns[1].Prompt != old.Text {
		t.Fatal(err)
	}
	if err := s.Rewind(ctx, "root", "older", usecase.Rewind{}); err != nil {
		t.Fatal(err)
	}
	if v := send(t, s, follow("rewound")); v.Turn.Compacted != 0 || !strings.Contains(last.Context, "oldbody") || strings.Contains(last.Context, "reply-third") {
		t.Fatal(v, last.Context)
	}
	for _, op := range []string{"move", "clear"} {
		if _, err := s.Compact(ctx, "root"); err != nil {
			t.Fatal(err)
		}
		if op == "move" {
			err = s.Move(ctx, "root", "/other")
		} else {
			err = s.Clear(ctx, "root")
		}
		if err != nil {
			t.Fatal(err)
		}
		if n, e := s.Compact(ctx, "root"); e == nil || n != 0 {
			t.Fatal(n, e)
		}
		if v := send(t, s, follow(op)); v.Turn.Compacted != 0 || last.Context != "" {
			t.Fatal(op, last)
		}
	}
}

// A summary is written outside the journal, so another client can add or
// rewind turns before it is saved.
func TestCompactRejectsAnOutdatedSummary(t *testing.T) {
	ctx := t.Context()
	s := open(t, newStore(t), func(context.Context, agent.Request, agent.Hooks) (agent.Result, error) {
		return agent.Result{Text: "ok"}, nil
	})
	send(t, s, first("root"))
	send(t, s, follow("second"))
	if n, err := s.CompactWithSummary(ctx, "root", "root", "old summary"); !errors.Is(err, usecase.ErrCompactStale) || n != 0 {
		t.Fatal(n, err)
	}
	if th := readThread(t, s, "root"); th.CompactedThrough != "" || th.CompactionSummary != "" {
		t.Fatal(th)
	}
	if n, err := s.CompactWithSummary(ctx, "root", "second", "summary"); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	if th := readThread(t, s, "root"); th.CompactedThrough != "second" || th.CompactionSummary != "summary" {
		t.Fatal(th)
	}
}

func TestCompactFailsClosedOnMissingBoundary(t *testing.T) {
	s := open(t, newStore(t), func(context.Context, agent.Request, agent.Hooks) (agent.Result, error) { return agent.Result{}, nil })
	send(t, s, first("root"))
	ctx := t.Context()
	if err := s.Tx.RunWritable(ctx, func(w tx.WritableTx) error {
		thread, _, err := s.Threads.Thread(ctx, w, "root")
		if err != nil {
			return err
		}
		thread.CompactedThrough = "no-longer-visible"
		return s.Threads.SaveThread(ctx, w, thread)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Send(ctx, follow("bad"), agent.Hooks{}); !errors.Is(err, domain.ErrStale) {
		t.Fatal(err)
	}
	if n, err := s.Compact(ctx, "root"); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	send(t, s, follow("bad"))
}
