package usecase_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/meter"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestUsageSkipsImportedAndRunningTurnsButCountsLaterWork(t *testing.T) {
	s := idleService(t)
	s.Quotas = nil
	s.Prices = func() (meter.Prices, error) { return meter.Prices{}, nil }
	ctx := t.Context()
	err := s.Tx.RunWritable(ctx, func(w tx.WritableTx) error {
		for i, key := range []string{"import", "paid", "running"} {
			target := policy.Target{Provider: "pi", Model: "chosen", Profile: "one"}
			turn := domain.Turn{Key: key, At: policy.Anchor{Thread: "root", Target: target, Head: uint64(i), Epoch: 1}, Status: domain.Completed, Ended: s.Now()}
			turn.Reply.Usage.Tokens = new(int64(19))
			if i == 0 {
				turn.Route = policy.Imported
			}
			if i == 2 {
				turn.Status = domain.Running
			}
			if err := s.Conversation.SaveTurn(ctx, w, turn); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if data, err := s.Usage(ctx, "root"); err != nil || len(data) != 1 || data[0].Key != "paid" {
		t.Fatal(data, err)
	}
	report, err := s.Report(ctx, "root", "24h", "chosen", "")
	if err != nil || len(report.Rows) != 1 || report.Rows[0].Turns != 1 || report.Rows[0].Tokens != 19 {
		t.Fatal(report, err)
	}
}

func TestUsageRetainsLastQuotaByProfile(t *testing.T) {
	ctx := t.Context()
	var tick int64
	count := int64(37)
	calls := 0
	s := open(t, newStore(t), func(_ context.Context, r agent.Request, _ agent.Hooks) (agent.Result, error) {
		calls++
		out := agent.Result{Usage: agent.Usage{SessionTokens: &count}}
		if r.Key == "a" {
			out.Usage.Limits = []agent.Quota{{Name: "weekly", UsedPercent: 60}}
		}
		return out, nil
	})
	s.Now = func() time.Time { tick++; return time.Unix(tick, 0) }
	original := send(t, s, first("a"))
	count = 99
	send(t, s, first("b"))
	send(t, s, usecase.Submit{Thread: "a", Provider: "b", Text: "hi", Key: "c"})
	v, err := s.Usage(ctx, "")
	if err != nil || len(v) != 2 {
		t.Fatal(v, err)
	}
	if v[0].Thread != "b" || v[0].Key != "b" || *v[0].Usage.SessionTokens != 99 || !v[0].LimitsAt.Equal(original.Turn.Ended) || len(v[0].Usage.Limits) != 1 || v[0].Usage.Limits[0].UsedPercent != 60 || len(v[1].Usage.Limits) != 0 {
		t.Fatal(v)
	}
	scoped, err := s.Usage(ctx, "a")
	if err != nil || len(scoped) != 2 || *scoped[0].Usage.SessionTokens != 37 {
		t.Fatal(scoped, err)
	}
	if _, err := s.Usage(ctx, "unknown"); !errors.Is(err, domain.ErrMissing) {
		t.Fatal(err)
	}
	if calls != 3 {
		t.Fatalf("usage started a provider: %d calls", calls)
	}
}
func TestReportCountsEachCompletedTurnOnce(t *testing.T) {
	ctx := t.Context()
	seen := 0
	s := open(t, newStore(t), func(_ context.Context, r agent.Request, _ agent.Hooks) (agent.Result, error) {
		seen++
		total := int64(500)
		u := agent.Usage{SessionTokens: &total}
		if r.Key != "legacy" {
			u.Model = "observed"
			u.Breakdown = &meter.Tokens{Input: 42, Read: 8}
			u.Tokens = u.Breakdown.Total()
		}
		return agent.Result{Usage: u}, nil
	})
	a := first("a")
	a.Model = "alias"
	send(t, s, a)
	send(t, s, a)
	if err := s.Clear(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	send(t, s, first("legacy"))
	send(t, s, first("other"))
	for _, v := range []struct {
		id, model string
		rows      int
		turns     int64
	}{
		{"", "", 2, 2}, {"a", "observed", 1, 1}, {"", "alias", 0, 0}, {"", "observed", 1, 2},
	} {
		r, err := s.Report(ctx, v.id, "24h", v.model, "")
		if err != nil || len(r.Rows) != v.rows {
			t.Fatal(r, err)
		}
		for _, g := range r.Rows {
			if g.Model == "" {
				if g.Measured != 0 || g.Tokens != 0 || g.Turns != 1 {
					t.Fatal(g)
				}
			} else if g.Model != "observed" || g.Tokens != 50*v.turns || g.Breakdown.Read != 8*v.turns || int64(g.Turns) != v.turns {
				t.Fatal(g)
			}
		}
	}
	if _, err := s.Report(ctx, "missing", "7d", "", ""); !errors.Is(err, domain.ErrMissing) {
		t.Fatal(err)
	}
	s.Prices = func() (meter.Prices, error) { return meter.Prices{}, context.Canceled }
	if _, err := s.Report(ctx, "", "bad", "", ""); !errors.Is(err, meter.ErrPeriod) {
		t.Fatal(err)
	}
	if _, err := s.Report(ctx, "", "7d", "-flag", ""); err == nil || errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := s.Report(ctx, "", "7d", "", ""); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if seen != 3 {
		t.Fatal(seen)
	}
}

func TestGroupedReportFollowsWorktreeChildrenAndMoves(t *testing.T) {
	ctx := t.Context()
	var child string
	s := open(t, newStore(t), func(run context.Context, r agent.Request, _ agent.Hooks) (agent.Result, error) {
		if r.Key == "root" {
			got, err := (*r.Delegate)(run, agent.ToolInput{Target: "claude/opus", Task: "work", Worktree: true})
			if err != nil || got.Status != "completed" {
				t.Fatal(got, err)
			}
			child = got.Thread
		}
		if r.Key == "moved" {
			return agent.Result{}, nil
		}
		v := meter.Tokens{Input: 10, Output: 3}
		return agent.Result{Usage: agent.Usage{Model: "m", Tokens: v.Total(), Breakdown: &v}}, nil
	})
	s.Home, s.Workspaces = testHome, &testWork{}
	in := first("root")
	in.Delegate, in.AutoDelegate, in.DelegateTargets = true, true, "claude/opus"
	send(t, s, in)
	if err := s.Move(ctx, "root", "/elsewhere"); err != nil {
		t.Fatal(err)
	}
	send(t, s, usecase.Submit{Thread: "root", Key: "moved", Text: "more"})
	line, err := s.Context(ctx, child)
	if err != nil || line.Thread.Workspace.Directory == "" || line.Thread.Workspace.Directory == "/project" {
		t.Fatal(line.Thread, err)
	}

	byProject, err := s.Report(ctx, "", "all", "", "project")
	if err != nil || byProject.GroupBy != "project" || len(byProject.Rows) != 3 {
		t.Fatal(byProject, err)
	}
	if g := byProject.Rows[0]; g.Project != "/elsewhere" || g.Turns != 1 || g.Measured != 0 || g.Detailed != 0 {
		t.Fatal(g)
	}
	for _, g := range byProject.Rows[1:] {
		if g.Project != "/project" || g.Session != "" || g.Title != "" || g.Tokens != 13 || g.Breakdown != (meter.Tokens{Input: 10, Output: 3}) {
			t.Fatal(g)
		}
	}
	bySession, err := s.Report(ctx, "", "all", "m", "session")
	if err != nil || len(bySession.Rows) != 2 {
		t.Fatal(bySession, err)
	}
	for i, id := range []string{child, "root"} {
		if g := bySession.Rows[i]; g.Session != id || g.Project != "/project" || g.Title == "" || g.Turns != 1 {
			t.Fatal(g)
		}
	}
	scoped, err := s.Report(ctx, "root", "all", "", "project")
	if err != nil || len(scoped.Rows) != 2 || scoped.Rows[1].Turns != 1 {
		t.Fatal(scoped, err)
	}
	plain, err := s.Report(ctx, child, "all", "", "")
	if err != nil || plain.GroupBy != "" || len(plain.Rows) != 1 || plain.Rows[0].Project != "" || plain.Rows[0].Session != "" {
		t.Fatal(plain, err)
	}
	if _, err := s.Report(ctx, "", "all", "", "model"); !errors.Is(err, meter.ErrGroup) {
		t.Fatal(err)
	}
}
