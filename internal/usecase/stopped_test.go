package usecase_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/catalog"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestLimitStatusSnoozeAndReopen(t *testing.T) {
	ctx := t.Context()
	early, late := time.Unix(50, 0).UTC(), time.Unix(90, 0).UTC()
	s := open(t, newStore(t), func(ctx context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
		if r.Key == "done" {
			return agent.Result{Text: "done"}, nil
		}
		stop := &agent.StopLimit{Kind: agent.UsageLimit, Windows: []agent.LimitWindow{{Name: "five", ResetsAt: &early}, {Name: "week", ResetsAt: &late}}}
		return agent.Result{Usage: agent.Usage{Limit: stop}}, stop
	})
	v := send(t, s, first("root"))
	if v.Turn.Status != domain.Failed || v.Turn.Reply.Usage.Limit == nil {
		t.Fatal(v)
	}
	snooze := usecase.ThreadChange{Action: "snooze", Value: "reset"}
	for method, want := range map[string]error{"turn": errStorage, "missing": domain.ErrStale} {
		if _, err := inject(s, method, 1).Status(ctx, "root", ""); !errors.Is(err, want) {
			t.Fatal(method, err)
		}
		if err := inject(s, method, 1).Organize(ctx, "root", snooze); !errors.Is(err, want) {
			t.Fatal(method, err)
		}
	}
	status := func(limited bool) usecase.ThreadStatus {
		t.Helper()
		a, err := s.Status(ctx, "root", "")
		if err != nil || limited != (a.Limit != nil) || limited != (a.Thread.LimitedBy != "") {
			t.Fatal(a, err)
		}
		if limited {
			if a.Limit.Kind != agent.UsageLimit || len(a.Limit.Windows) != 2 || a.Limit.Windows[1].ResetsAt.Unix() != 90 {
				t.Fatal(a)
			}
			a.Limit.Kind = agent.SpendLimit
			*a.Limit.Windows[1].ResetsAt = time.Unix(0, 0)
		}
		return a
	}
	status(true)
	if err := s.Organize(ctx, "root", snooze); err != nil {
		t.Fatal(err)
	}
	if a := status(true); a.Thread.Layout.Section != catalog.Snoozed || !a.Thread.Layout.Until.Equal(late) {
		t.Fatal(a)
	}
	s.Now = func() time.Time { return late }
	if a := status(true); a.Thread.Layout.Section == catalog.Snoozed {
		t.Fatal(a)
	}
	if err := s.Organize(ctx, "root", snooze); err == nil {
		t.Fatal("accepted past reset")
	}
	send(t, s, follow("done"))
	status(false)
	if err := s.Organize(ctx, "root", snooze); err == nil {
		t.Fatal("stale reset")
	}
	usage, err := s.Usage(ctx, "root")
	if err != nil || len(usage) != 1 || usage[0].Usage.Limit != nil {
		t.Fatal(usage, err)
	}
	if v := send(t, s, first("root")); !v.Replayed || v.Turn.Reply.Usage.Limit == nil {
		t.Fatal(v)
	}
	status(false)
}

func TestLimitFollowsOnlyCurrentThreadHead(t *testing.T) {
	ctx := t.Context()
	s := open(t, newStore(t), func(context.Context, agent.Request, agent.Hooks) (agent.Result, error) {
		e := &agent.StopLimit{Kind: agent.SpendLimit}
		return agent.Result{Usage: agent.Usage{Limit: e}}, e
	})
	send(t, s, first("root"))
	if err := s.Configure(ctx, "root", "a", ""); err != nil {
		t.Fatal(err)
	}
	if a, e := s.Status(ctx, "root", ""); e != nil || a.Thread.LimitedBy != "root" {
		t.Fatal(a, e)
	}
	if err := s.Organize(ctx, "root", usecase.ThreadChange{Action: "snooze", Value: "reset"}); err == nil {
		t.Fatal("invented a reset")
	}
	for key, op := range map[string]func() error{
		"clear":  func() error { return s.Clear(ctx, "root") },
		"move":   func() error { return s.Move(ctx, "root", "/moved") },
		"model":  func() error { return s.Configure(ctx, "root", "b", "model") },
		"rewind": func() error { return s.Rewind(ctx, "root", "rewind", usecase.Rewind{}) },
	} {
		send(t, s, follow(key))
		if e := op(); e != nil {
			t.Fatal(key, e)
		}
		if a, e := s.Status(ctx, "root", ""); e != nil || a.Thread.LimitedBy != "" || a.Limit != nil {
			t.Fatal(key, a, e)
		}
	}
}
