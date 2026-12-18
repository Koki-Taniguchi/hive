package usecase_test

import (
	"context"
	"errors"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
)

func TestProviderCannotRequestInputAfterReturning(t *testing.T) {
	for _, failure := range []bool{false, true} {
		name := "success"
		if failure {
			name = "failed"
		}
		t.Run(name, func(t *testing.T) {
			var retained agent.Hooks
			calls := 0
			s := open(t, newStore(t), func(_ context.Context, _ agent.Request, h agent.Hooks) (agent.Result, error) {
				retained = h
				if failure {
					return agent.Result{}, errors.New("provider stopped")
				}
				return agent.Result{}, nil
			})
			_, err := s.Send(t.Context(), first("request"), agent.Hooks{
				Input:   func(agent.Question) []string { calls++; return []string{"ok"} },
				Confirm: func(agent.Approval) agent.Decision { calls++; return agent.Decision{Allow: true} },
			})
			if err != nil {
				t.Fatal(err)
			}
			allowed := retained.Ask("request", "write", "late")
			answers := retained.Answer(agent.Question{Run: "request", Origin: "test", Text: "later?", Freeform: true})
			if calls != 0 || allowed || answers != nil {
				t.Fatal("expired hooks called the client", calls, allowed, answers)
			}
		})
	}
}

func TestOnlyDurablyAdmittedRunsAnnounceStart(t *testing.T) {
	ctx := t.Context()
	setup := newStore(t)
	starts, runs := 0, 0
	s := open(t, setup, func(_ context.Context, _ agent.Request, h agent.Hooks) (agent.Result, error) {
		runs++
		if h.Started != nil || starts != runs {
			t.Fatal("start notification leaked to driver or out of order", starts, runs)
		}
		return agent.Result{}, nil
	})
	observer := open(t, setup, nil)
	hooks := agent.Hooks{Started: func(thread, key string) {
		starts++
		view, err := observer.Show(ctx, "root")
		if starts > 2 || len(view.Turns) != starts || thread != "root" || key != []string{"root", "follow"}[starts-1] || err != nil || view.Thread.Active != key || view.Turns[starts-1].Status != domain.Running {
			t.Fatal(starts, thread, key, err, view)
		}
	}}
	c := first("root")
	if _, err := inject(s, "workspace", 1).Send(ctx, c, hooks); !errors.Is(err, errStorage) || starts != 0 {
		t.Fatal(err, starts)
	}
	if _, err := inject(s, "insert", 1).Send(ctx, c, hooks); !errors.Is(err, errStorage) || starts != 0 {
		t.Fatal(err, starts)
	}
	if _, err := s.Send(ctx, c, hooks); err != nil {
		t.Fatal(err)
	}
	if v, err := s.Send(ctx, c, hooks); err != nil || !v.Replayed || starts != 1 {
		t.Fatal(err, v, starts)
	}
	if _, err := s.Send(ctx, follow("follow"), hooks); err != nil || starts != 2 || runs != 2 {
		t.Fatal(err, starts, runs)
	}
}
