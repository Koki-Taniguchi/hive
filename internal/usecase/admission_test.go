package usecase_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/history"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

type interleave struct {
	tx.Runner
	before func()
}

func (t *interleave) RunWritable(ctx context.Context, f func(tx.WritableTx) error) error {
	if t.before != nil {
		advance := t.before
		t.before = nil
		advance()
	}
	return t.Runner.RunWritable(ctx, f)
}

func TestAdmissionRechecksParentInsideWrite(t *testing.T) {
	fixture := newStore(t)
	s, peer := open(t, fixture, nil), open(t, fixture, nil)
	parent := domain.Thread{ID: "parent", Project: "/project", Epoch: 1, Target: policy.Target{Provider: "codex"}}
	saveThread(t, peer, parent)
	s.Tx = &interleave{Runner: s.Tx, before: func() {
		parent.Epoch++
		saveThread(t, peer, parent)
	}}
	c := usecase.Submit{Parent: parent.ID, Key: "new", WorkspaceOnly: true, Text: "hi"}
	if _, err := s.Send(t.Context(), c, agent.Hooks{}); !errors.Is(err, usecase.ErrChanged) {
		t.Fatal(err)
	}
	if _, err := peer.Show(t.Context(), "new"); !errors.Is(err, domain.ErrMissing) {
		t.Fatal(err)
	}
}

func TestAdmissionLosesThreadOrGlobalNotesBeforeReservation(t *testing.T) {
	for _, tc := range []struct {
		method string
		want   error
	}{{"missingThread", usecase.ErrChanged}, {"memory", errStorage}} {
		t.Run(tc.method, func(t *testing.T) {
			s := idleService(t)
			c := follow("ask")
			c.IncludeGlobal, c.SkipMemory = true, true
			if _, err := inject(s, tc.method, 2).Send(t.Context(), c, agent.Hooks{}); !errors.Is(err, tc.want) {
				t.Fatal(err)
			}
			if th := assertContext(t, s, "root"); th.Head != 0 || th.Active != "" {
				t.Fatal(th)
			}
		})
	}
}

func TestHandoffRespectsTheCapacityReportedForTheCurrentModel(t *testing.T) {
	calls := 0
	s := open(t, newStore(t), func(_ context.Context, r agent.Request, _ agent.Hooks) (agent.Result, error) {
		calls++
		return agent.Result{Session: "native", Usage: agent.Usage{Capacity: new(int64(4096)), Context: new(int64(1200))}}, nil
	})
	send(t, s, first("root"))
	followup := follow("large")
	followup.Text = strings.Repeat("a", 2049)
	if _, err := s.Send(t.Context(), followup, agent.Hooks{}); !errors.Is(err, history.ErrBudget) || calls != 1 {
		t.Fatal(err, calls)
	}
	followup.Model = "fresh"
	if got := send(t, s, followup); got.Turn.Route != policy.Handoff || calls != 2 {
		t.Fatal(got, calls)
	}
}

func TestFirstTurnAvoidsReadingHistory(t *testing.T) {
	s := open(t, newStore(t), func(context.Context, agent.Request, agent.Hooks) (agent.Result, error) { return agent.Result{}, nil })
	if got := send(t, inject(s, "history", 1), first("root")); got.Turn.Route != policy.Fresh {
		t.Fatal(got)
	}
}

func TestSnapshotChangeBeforeCommit(t *testing.T) {
	for _, kind := range []string{"notes", "configure", "clear", "receipt"} {
		t.Run(kind, func(t *testing.T) {
			fixture := newStore(t)
			ctx := t.Context()
			executed := 0
			var last agent.Request
			f := runFunc(func(_ context.Context, r agent.Request, _ agent.Hooks) (agent.Result, error) {
				executed++
				last = r
				return agent.Result{Session: "session"}, nil
			})
			s, other := open(t, fixture, f), open(t, fixture, f)
			v := "stale"
			if err := s.EditNote(ctx, "/project", "key", &v); err != nil {
				t.Fatal(err)
			}
			send(t, s, first("one"))
			s.Tx = &interleave{Runner: s.Tx, before: func() {
				var err error
				switch kind {
				case "notes":
					v = "current"
					err = other.EditNote(ctx, "/project", "key", &v)
				case "configure":
					err = other.Configure(ctx, "one", "b", "new")
				case "clear":
					err = other.Clear(ctx, "one")
				case "receipt":
					send(t, other, first("two"))
				}
				if err != nil {
					t.Fatal(err)
				}
			}}
			req := usecase.Submit{Thread: "one", Key: "two", Text: "follow", IncludeMemory: true}
			_, err := s.Send(ctx, req, agent.Hooks{Started: func(string, string) { t.Fatal("admission was not committed") }})
			want, calls := usecase.ErrChanged, 1
			if kind == "receipt" {
				want, calls = domain.ErrConflict, 2
			}
			if !errors.Is(err, want) || executed != calls {
				t.Fatal(err, executed)
			}
			line, err := s.Show(ctx, "one")
			if err != nil || line.Thread.Active != "" || len(line.Turns) != 1 {
				t.Fatal(line, err)
			}
			if kind == "receipt" {
				return
			}
			out := send(t, s, req)
			if out.Replayed || executed != 2 {
				t.Fatal(out, executed)
			}
			switch kind {
			case "notes":
				if strings.Contains(last.Context, "stale") || !strings.Contains(last.Context, "current") {
					t.Fatal(last)
				}
			case "configure":
				if last.Model != "new" || out.Turn.At.Target.Provider != "b" {
					t.Fatal(last)
				}
			case "clear":
				if strings.Contains(last.Context, "alpha") || out.Turn.At.Epoch != 2 {
					t.Fatal(last)
				}
			}
		})
	}
}
