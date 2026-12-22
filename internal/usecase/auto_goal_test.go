package usecase_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/guardian"
	"github.com/Koki-Taniguchi/hive/internal/meter"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func autoGoalTestSettings() (domain.Settings, error) { return domain.Settings{}, nil }

func autoRoot() usecase.Submit {
	c := first("root")
	c.Shadow, c.MCP, c.Text = true, true, "Implement the parser and run the tests"
	return c
}

func TestAutoGoalLifecycle(t *testing.T) {
	ctx, fixture := t.Context(), newStore(t)
	other := open(t, fixture, nil)
	work := new(testWork)
	const initial, proposed, reason = "No push", "Ship the lexer", "The user switched to the lexer"
	var last agent.Request
	var notices []string
	var calls, runs int
	s := open(t, fixture, func(ctx context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
		last = r
		runs++
		if r.Key == "root" {
			if r.Prompt != autoRoot().Text || r.Permission != "" || len(notices) != 1 || r.Delegate == nil {
				t.Fatal(r, notices)
			}
			other.Relay = *r.Delegate
			got, err := other.CallTool(ctx, r.Grant, "update_steps", agent.ToolInput{Steps: []activity.Step{{Title: "git push", Status: activity.StepInProgress}}})
			if err != nil || got.(map[string]any)["goal_source"] != "auto_goal" || got.(map[string]any)["goal"] != guardian.WrapUntrusted(initial) {
				t.Fatal(got, err)
			}
		}
		return agent.Result{Session: "native-" + r.Key, Text: "done"}, nil
	})
	s.Workspaces, s.Settings = work, autoGoalTestSettings
	var warning string
	h := agent.Hooks{
		Activity: func(e activity.Event) { warning = e.StepWarnings },
		Goal: func(goal, why string, rev uint64) {
			th := readThread(t, other, "root")
			if th.GoalRevision != rev || th.GoalReason != why || (th.Goal != goal && th.GoalProposal != goal) {
				t.Fatal(th, goal, why, rev)
			}
			if err := s.ResolveGoal(ctx, "root", true, rev); !errors.Is(err, domain.ErrBusy) {
				t.Fatal(err)
			}
			notices = append(notices, goal)
		},
	}
	planner := func(ctx context.Context, _ domain.Settings, th domain.Thread, prompt string) usecase.DraftForTest {
		calls++
		saved := readThread(t, other, th.ID)
		if saved.Active == "" || len(work.prepared) != runs+1 || th.Target != saved.Target {
			t.Fatal(saved, work)
		}
		draft := usecase.DraftForTest{Calls: []usecase.PlannerCallForTest{{Target: policy.Target{Provider: "claude", Model: "default", Profile: "test"}, Usage: agent.Usage{Model: "planner", Breakdown: &meter.Tokens{Input: 3, Output: 2}}}}}
		switch prompt {
		case autoRoot().Text:
			if th.Goal != "" {
				t.Fatal(th)
			}
			draft.Goal = initial
		case "prompt-revise", "prompt-again", "prompt-override":
			draft.Goal, draft.Reason = proposed, reason
		}
		return draft
	}
	run := func(c usecase.Submit) usecase.Outcome {
		t.Helper()
		v, err := s.SendWithPlanner(ctx, c, h, planner)
		if err != nil || v.Turn.Status != domain.Completed || v.Turn.Prompt != c.Text {
			t.Fatal(v, err)
		}
		return v
	}
	firstTurn := run(autoRoot()).Turn
	if firstTurn.GoalNotice != initial || firstTurn.GoalReason != "" || firstTurn.GoalRevision != 1 || len(firstTurn.PlannerUsage) != 1 || firstTurn.PlannerUsage[0].Tokens != 5 || !strings.Contains(warning, "rules out pushes") {
		t.Fatal(firstTurn, warning)
	}
	if th := readThread(t, other, "root"); !th.GoalAuto || th.GoalDelivered != 0 || th.GoalRevision != 1 {
		t.Fatal(th)
	}
	if v := run(autoRoot()); !v.Replayed || v.Turn.GoalRevision != 1 || calls != 1 || runs != 1 || len(notices) != 1 {
		t.Fatal(v, calls, runs, notices)
	}
	if v := run(shadow("revise")).Turn; v.Route != policy.Handoff || v.GoalNotice != proposed || v.GoalReason != reason || v.GoalRevision != 2 || !strings.Contains(last.Prompt, initial) || strings.Contains(last.Prompt, proposed) {
		t.Fatal(v, last)
	}
	if v := run(shadow("pending")).Turn; v.Route != policy.Resume || calls != 2 || len(notices) != 2 || v.GoalNotice != "" {
		t.Fatal(v, calls, notices)
	}
	if err := s.ResolveGoal(ctx, "root", true, 1); !errors.Is(err, domain.ErrGoalChanged) {
		t.Fatal(err)
	}
	if err := other.ResolveGoal(ctx, "root", false, 2); err != nil {
		t.Fatal(err)
	}
	if th := readThread(t, s, "root"); th.Goal != initial || !th.GoalAuto || th.GoalProposal != "" || th.GoalReason != "" || th.GoalRevision != 3 || th.GoalDelivered != 3 {
		t.Fatal(th)
	}
	if v := run(shadow("again")).Turn; v.Route != policy.Resume || v.GoalRevision != 4 {
		t.Fatal(v)
	}
	if err := s.ResolveGoal(ctx, "root", false, 2); !errors.Is(err, domain.ErrGoalChanged) {
		t.Fatal(err)
	}
	if err := s.ResolveGoal(ctx, "root", true, 4); err != nil {
		t.Fatal(err)
	}
	if th := readThread(t, other, "root"); th.Goal != proposed || th.GoalAuto || th.GoalProposal != "" || th.GoalRevision != 5 {
		t.Fatal(th)
	}
	if v := run(shadow("accepted")).Turn; v.Route != policy.Handoff || !strings.Contains(last.Prompt, proposed) || v.GoalNotice != "" {
		t.Fatal(v, last)
	}
	report, err := other.Report(ctx, "root", "all", "planner", "session")
	if err != nil || len(report.Rows) != 1 || report.Rows[0].Tokens != 20 || report.Rows[0].Detailed != 4 || report.Rows[0].Session != "root" || report.Rows[0].Provider != "claude" {
		t.Fatal(report, err)
	}
	setGoal(t, s, "Manual", 5)
	run(shadow("override"))
	setGoal(t, s, "", 7)
	if err := s.ResolveGoal(ctx, "root", true, 7); !errors.Is(err, domain.ErrGoalChanged) {
		t.Fatal(err)
	}
	if v := run(shadow("cleared")).Turn; v.Route != policy.Handoff || calls != 5 || strings.Contains(last.Prompt, reminderStart) {
		t.Fatal(v, calls, last)
	}
}

func TestAutoGoalSteersAndCompaction(t *testing.T) {
	ctx, fixture := t.Context(), newStore(t)
	var last agent.Request
	s := open(t, fixture, func(ctx context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
		last = r
		if r.Key == "root" {
			h.Steering(func(_ context.Context, key, text string) (agent.Delivery, error) { return agent.Delivery(key), nil })
		}
		return agent.Result{Text: "done"}, nil
	})
	s.Settings = autoGoalTestSettings
	var revisions []uint64
	h := agent.Hooks{
		Goal: func(goal, reason string, rev uint64) {
			revisions = append(revisions, rev)
			if rev == 2 && readThread(t, s, "root").Active != "" {
				t.Fatal("not committed")
			}
		},
		Steering: func(f agent.SteerFunc) {
			for _, d := range []agent.Delivery{agent.Accepted, agent.Rejected, agent.Unknown, agent.Queued} {
				if got, err := f(ctx, string(d), string(d)+" instruction"); err != nil || got != d {
					t.Fatal(got, err)
				}
			}
		},
	}
	n := int64(7)
	plan := func(_ context.Context, _ domain.Settings, th domain.Thread, prompt string) usecase.DraftForTest {
		draft := usecase.DraftForTest{Goal: "Original", Calls: []usecase.PlannerCallForTest{{Target: policy.Target{Provider: "codex", Model: "planner"}, Usage: agent.Usage{Tokens: &n}}}}
		if th.Goal != "" {
			if th.Goal != "Original" || prompt != "accepted instruction\nqueued instruction" {
				t.Fatal(th, prompt)
			}
			draft.Goal, draft.Reason = "Proposed", "Steered"
		}
		return draft
	}
	v, err := s.SendWithPlanner(ctx, autoRoot(), h, plan)
	if err != nil || len(revisions) != 2 || revisions[0] != 1 || revisions[1] != 2 || v.Turn.GoalRevision != 2 || v.Turn.GoalNotice != "Proposed" || v.Turn.GoalReason != "Steered" || len(v.Turn.PlannerUsage) != 2 || v.Turn.PlannerUsage[1].Tokens != 7 {
		t.Fatal(v, revisions, err)
	}
	if _, err := s.CompactWithSummary(ctx, "root", "summary"); err != nil {
		t.Fatal(err)
	}
	if v := send(t, s, shadow("next")).Turn; v.Compacted != 1 || !strings.Contains(last.Prompt, "Original") || strings.Contains(last.Prompt, "Proposed") {
		t.Fatal(v, last)
	}
	if th := readThread(t, s, "root"); th.Goal != "Original" || th.GoalProposal != "Proposed" || !th.GoalAuto {
		t.Fatal(th)
	}
	if r, err := s.Report(ctx, "root", "all", "planner", ""); err != nil || len(r.Rows) != 1 || r.Rows[0].Tokens != 14 {
		t.Fatal(r, err)
	}
}

func TestAutoGoalSteeringOnFirstTurn(t *testing.T) {
	const original, steer, revised = "Ship the parser", "Switch to the lexer", "Ship the lexer"
	for _, tc := range []struct {
		name, initial string
		cancelReview  bool
	}{
		{name: "manual goal", initial: original},
		{name: "cancel during revision", cancelReview: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			c := autoRoot()
			c.InitialGoal = tc.initial
			s := open(t, newStore(t), func(_ context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
				if c.InitialGoal != "" && !strings.Contains(r.Prompt, c.InitialGoal) {
					t.Fatal(r.Prompt)
				}
				h.Steering(func(context.Context, string, string) (agent.Delivery, error) { return agent.Accepted, nil })
				return agent.Result{Session: "native", Text: "done"}, nil
			})
			s.Settings = autoGoalTestSettings
			h := agent.Hooks{Steering: func(f agent.SteerFunc) {
				if got, err := f(ctx, "switch", steer); err != nil || got != agent.Accepted {
					t.Fatal(got, err)
				}
			}}
			var reviewed bool
			plan := func(_ context.Context, _ domain.Settings, th domain.Thread, prompt string) usecase.DraftForTest {
				if th.Goal == "" && prompt == c.Text && c.InitialGoal == "" {
					return usecase.DraftForTest{Goal: original}
				}
				if reviewed || th.Goal != original || prompt != steer {
					t.Fatal(th, prompt)
				}
				reviewed = true
				if tc.cancelReview {
					cancel()
					return usecase.DraftForTest{}
				}
				return usecase.DraftForTest{Goal: revised, Reason: steer}
			}
			v, err := s.SendWithPlanner(ctx, c, h, plan)
			if err != nil || !reviewed || v.Turn.Status != domain.Completed || v.Turn.Reply.Text != "done" {
				t.Fatal(v, reviewed, err)
			}
			th := readThread(t, s, "root")
			if th.Goal != original || th.Active != "" {
				t.Fatal(th)
			}
			if tc.cancelReview {
				if replay := send(t, s, c); !replay.Replayed || replay.Turn.Status != domain.Completed || th.GoalProposal != "" {
					t.Fatal(replay, th)
				}
			} else if th.GoalAuto || th.GoalProposal != revised || v.Turn.GoalNotice != revised || v.Turn.GoalReason != steer {
				t.Fatal(v, th)
			}
		})
	}
}

func TestAutoGoalDraftCannotOverwriteANewerGoal(t *testing.T) {
	ctx := t.Context()
	s, _ := goalBench(t)
	s.Settings = autoGoalTestSettings
	plan := func(ctx context.Context, _ domain.Settings, th domain.Thread, _ string) usecase.DraftForTest {
		err := s.Tx.RunWritable(ctx, func(w tx.WritableTx) error {
			current, _, err := s.Threads.Thread(ctx, w, th.ID)
			if err != nil {
				return err
			}
			current.PinGoal("Newer")
			return s.Threads.SaveThread(ctx, w, current)
		})
		if err != nil {
			t.Fatal(err)
		}
		return usecase.DraftForTest{Goal: "Stale"}
	}
	v, err := s.SendWithPlanner(ctx, autoRoot(), agent.Hooks{}, plan)
	if err != nil || v.Turn.Status != domain.Failed || v.Turn.GoalNotice != "" || readThread(t, s, "root").Goal != "Newer" {
		t.Fatal(v, err)
	}
}

func TestAutoGoalGates(t *testing.T) {
	ctx := t.Context()
	for _, name := range []string{"plain", "repair", "manual", "clear", "secret", "control", "no settings", "bad settings", "workspace", "delegated"} {
		t.Run(name, func(t *testing.T) {
			s, last := goalBench(t)
			s.Settings = autoGoalTestSettings
			c := autoRoot()
			switch name {
			case "plain":
				c.Shadow = false
			case "repair":
				send(t, s, first("root"))
				setGoal(t, s, "Existing goal", 0)
				c = shadow("repair")
				c.SkipAutoGoal = true
			case "manual":
				c.InitialGoal = "Manual"
			case "clear":
				c.InitialGoalCleared = true
			case "secret":
				c.Text = "Use password=" + "correcthorse"
			case "control":
				c.Text = "Unexpected \u202e controls"
			case "no settings":
				s.Settings = nil
			case "bad settings":
				s.Settings = func() (domain.Settings, error) { return domain.Settings{}, errStorage }
			case "workspace":
				s.Workspaces = &testWork{fail: "prepare"}
			case "delegated":
				saveThread(t, s, domain.Thread{ID: "root", Project: "/project", DelegatedBy: "parent-turn", Target: policy.Target{Provider: "a"}, Epoch: 1})
				c = shadow("child")
			}
			noPlan := func(context.Context, domain.Settings, domain.Thread, string) usecase.DraftForTest {
				t.Fatal("unexpected planner invocation")
				return usecase.DraftForTest{}
			}
			v, err := s.SendWithPlanner(ctx, c, agent.Hooks{}, noPlan)
			if err != nil || (v.Turn.Status == domain.Failed) != (name == "workspace") || v.Turn.GoalNotice != "" {
				t.Fatal(v, err)
			}
			if name == "repair" && !strings.Contains(last.Prompt, "Existing goal") {
				t.Fatal(last)
			}
			if name == "clear" {
				if _, err := s.SendWithPlanner(ctx, shadow("later"), agent.Hooks{}, noPlan); err != nil {
					t.Fatal(err)
				}
				if th := readThread(t, s, "root"); !th.GoalCleared || th.GoalRevision != 1 {
					t.Fatal(th)
				}
				if err := s.Clear(ctx, "root"); err != nil {
					t.Fatal(err)
				}
				if th := readThread(t, s, "root"); th.GoalCleared || th.GoalRevision != 2 {
					t.Fatal(th)
				}
			}
		})
	}
}

func TestAutoGoalAtomicNotice(t *testing.T) {
	for _, tc := range []struct {
		method string
		n      int
	}{
		{"thread", 3}, {"stale", 3}, {"saveThread", 2}, {"saveTurn", 2},
	} {
		t.Run(tc.method, func(t *testing.T) {
			s, last := goalBench(t)
			s.Settings = autoGoalTestSettings
			broken := inject(s, tc.method, tc.n)
			h := agent.Hooks{Goal: func(string, string, uint64) { t.Fatal("published before commit") }}
			plan := func(context.Context, domain.Settings, domain.Thread, string) usecase.DraftForTest {
				return usecase.DraftForTest{Goal: "Rolled back"}
			}
			v, err := broken.SendWithPlanner(t.Context(), autoRoot(), h, plan)
			if err != nil || v.Turn.Status != domain.Failed || last.Key != "" || v.Turn.GoalNotice != "" {
				t.Fatal(v, err, last)
			}
			if th := readThread(t, s, "root"); th.GoalRevision != 0 || th.Goal != "" || th.Active != "" {
				t.Fatal(th)
			}
			if replay := send(t, s, autoRoot()); !replay.Replayed || replay.Turn.GoalRevision != 0 {
				t.Fatal(replay)
			}
		})
	}
}

func TestAutoGoalRejectsUnsafeDraftBeforePersistence(t *testing.T) {
	fixture := newStore(t)
	s := open(t, fixture, func(context.Context, agent.Request, agent.Hooks) (agent.Result, error) { return agent.Result{}, nil })
	s.Settings = autoGoalTestSettings
	send(t, s, first("root"))
	setGoal(t, s, "Manual", 0)
	bad := "password=" + "correcthorse"
	n := int64(8)
	for _, key := range []string{"empty", "unsafe", "reason", "missing"} {
		plan := func(context.Context, domain.Settings, domain.Thread, string) usecase.DraftForTest {
			switch key {
			case "unsafe":
				return usecase.DraftForTest{Goal: bad, Reason: "change"}
			case "reason":
				return usecase.DraftForTest{Goal: "Change", Reason: bad, Calls: []usecase.PlannerCallForTest{{Target: policy.Target{Provider: "codex"}, Usage: agent.Usage{Model: bad, Tokens: &n}}}}
			case "missing":
				return usecase.DraftForTest{Goal: "Change", Calls: []usecase.PlannerCallForTest{{Target: policy.Target{Provider: "codex"}}}}
			}
			return usecase.DraftForTest{}
		}
		v, err := s.SendWithPlanner(t.Context(), shadow(key), agent.Hooks{}, plan)
		if err != nil || v.Turn.Status != domain.Completed || v.Turn.GoalNotice != "" || v.Turn.GoalReason != "" || strings.Contains(fixture.Records(t), bad) {
			t.Fatal(key, err)
		}
	}
	if th := readThread(t, s, "root"); th.Goal != "Manual" || th.GoalProposal != "" || th.GoalRevision != 1 {
		t.Fatal(th)
	}
}
