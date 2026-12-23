package usecase_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/repository"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func plannerTokens(n int64) []usecase.PlannerCallForTest {
	return []usecase.PlannerCallForTest{{
		Target: policy.Target{Provider: "codex", Model: "planner"},
		Usage:  agent.Usage{Tokens: &n},
	}}
}

func TestAutoGoalRunsConcurrentlyWithProvider(t *testing.T) {
	ctx, fixture := t.Context(), newStore(t)
	work := new(testWork)
	planStarted := make(chan struct{})
	providerStarted := make(chan struct{})
	releasePlan := make(chan struct{})

	s := open(t, fixture, func(ctx context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
		if len(work.prepared) != 1 || len(work.captures) != 1 {
			t.Errorf("workspace not ready before provider: %+v", work)
		}
		close(providerStarted)
		<-planStarted
		close(releasePlan)
		return agent.Result{Session: "native", Text: "done"}, nil
	})
	s.Workspaces, s.Home, s.Settings = work, testHome, autoGoalTestSettings

	plan := func(ctx context.Context, _ domain.Settings, th domain.Thread, _ string) usecase.DraftForTest {
		if len(work.prepared) != 1 || len(work.captures) != 1 {
			t.Errorf("workspace not ready before planner: %+v", work)
		}
		close(planStarted)
		<-releasePlan
		return usecase.DraftForTest{Goal: "Ship the parser", Calls: plannerTokens(5)}
	}
	c := autoRoot()
	c.Checkpoints = true
	v, err := s.SendWithPlanner(ctx, c, agent.Hooks{}, plan)
	if err != nil || v.Turn.Status != domain.Completed || v.Turn.GoalNotice != "Ship the parser" || v.Turn.GoalRevision != 1 || len(v.Turn.PlannerUsage) != 1 {
		t.Fatal(v, err)
	}
	select {
	case <-providerStarted:
	default:
		t.Fatal("provider did not start")
	}
}

type checkpointHook struct {
	*testWork
	after func()
}

func (w checkpointHook) Capture(ctx context.Context, t domain.Thread, run, phase string) (domain.Snapshot, error) {
	if phase == "after" {
		w.after()
	}
	return w.testWork.Capture(ctx, t, run, phase)
}

func TestCheckpointAfterTheRun(t *testing.T) {
	for _, stop := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		driverDone, goalSaved := make(chan struct{}), make(chan struct{})
		s := open(t, newStore(t), func(context.Context, agent.Request, agent.Hooks) (agent.Result, error) {
			defer close(driverDone)
			return agent.Result{Text: "done"}, nil
		})
		s.Home, s.Settings = testHome, autoGoalTestSettings
		s.Workspaces = checkpointHook{new(testWork), func() {
			if stop {
				cancel()
			} else {
				<-goalSaved // the opening plan saves the turn meanwhile
			}
		}}
		plan := func(call context.Context, _ domain.Settings, _ domain.Thread, _ string) usecase.DraftForTest {
			<-driverDone
			if stop {
				<-call.Done()
			}
			return usecase.DraftForTest{Goal: "Ship the parser"}
		}
		c := autoRoot()
		c.Checkpoints = true
		v, err := s.SendWithPlanner(ctx, c, agent.Hooks{Goal: func(string, string, uint64) { close(goalSaved) }}, plan)
		if err != nil || v.Turn.Status != domain.Completed || v.Turn.Reply.Text != "done" || v.Turn.After.Tree != "after" || (v.Turn.GoalNotice == "") != stop {
			t.Fatal(stop, v, err)
		}
	}
}

func TestAutoGoalSlowerThanRunIsRecordedOnce(t *testing.T) {
	ctx, fixture := t.Context(), newStore(t)
	providerDone := make(chan struct{})
	var notices []uint64
	var mu sync.Mutex

	s := open(t, fixture, func(context.Context, agent.Request, agent.Hooks) (agent.Result, error) {
		defer close(providerDone)
		return agent.Result{Session: "native", Text: "done"}, nil
	})
	s.Settings = autoGoalTestSettings
	h := agent.Hooks{
		Goal: func(notice, reason string, rev uint64) {
			mu.Lock()
			notices = append(notices, rev)
			mu.Unlock()
		},
	}
	plan := func(context.Context, domain.Settings, domain.Thread, string) usecase.DraftForTest {
		<-providerDone
		return usecase.DraftForTest{Goal: "Slow goal", Calls: plannerTokens(7)}
	}
	v, err := s.SendWithPlanner(ctx, autoRoot(), h, plan)
	if err != nil || v.Turn.Status != domain.Completed || v.Turn.Reply.Text != "done" ||
		v.Turn.GoalNotice != "Slow goal" || v.Turn.GoalRevision != 1 || len(v.Turn.PlannerUsage) != 1 || v.Turn.PlannerUsage[0].Tokens != 7 {
		t.Fatal(v, err)
	}
	if len(notices) != 1 || notices[0] != 1 {
		t.Fatalf("goal announced %v, want [1]", notices)
	}
	if th := readThread(t, s, "root"); th.Goal != "Slow goal" || th.GoalRevision != 1 || th.Active != "" {
		t.Fatal(th)
	}
}

func TestAutoGoalCancelDuringPlannerReturnsPromptly(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	planStarted := make(chan struct{})
	planExited := make(chan struct{})
	providerStarted := make(chan struct{})

	s := open(t, newStore(t), func(runCtx context.Context, _ agent.Request, _ agent.Hooks) (agent.Result, error) {
		close(providerStarted)
		<-runCtx.Done()
		return agent.Result{}, runCtx.Err()
	})
	s.Settings = autoGoalTestSettings

	plan := func(planCtx context.Context, _ domain.Settings, _ domain.Thread, _ string) usecase.DraftForTest {
		defer close(planExited)
		close(planStarted)
		<-planCtx.Done()
		return usecase.DraftForTest{Goal: "Should drop", Calls: plannerTokens(3)}
	}
	go func() {
		<-planStarted
		<-providerStarted
		cancel()
	}()
	v, err := s.SendWithPlanner(ctx, autoRoot(), agent.Hooks{
		Goal: func(string, string, uint64) { t.Error("unexpected goal notice on cancelled turn") },
	}, plan)
	if err != nil || v.Turn.Status != domain.Interrupted || v.Turn.GoalNotice != "" || len(v.Turn.PlannerUsage) != 1 || v.Turn.PlannerUsage[0].Tokens != 3 {
		t.Fatal(v, err)
	}
	select {
	case <-planExited:
	default:
		t.Fatal("planner goroutine outlived execute")
	}
	if th := readThread(t, s, "root"); th.Goal != "" || th.GoalRevision != 0 {
		t.Fatal(th)
	}
}

type blockingTurnStore struct {
	repository.Conversation
	onSave func(domain.Turn)
}

func (b blockingTurnStore) SaveTurn(ctx context.Context, w tx.WritableTx, turn domain.Turn) error {
	if b.onSave != nil {
		b.onSave(turn)
	}
	return b.Conversation.SaveTurn(ctx, w, turn)
}

func TestAutoGoalAndSteerSaveConcurrentlyWithoutLosingFields(t *testing.T) {
	t.Run("steer_while_planner_blocked", func(t *testing.T) {
		ctx := t.Context()
		planStarted := make(chan struct{})
		releasePlan := make(chan struct{})
		s := open(t, newStore(t), func(_ context.Context, _ agent.Request, h agent.Hooks) (agent.Result, error) {
			<-planStarted
			h.Steering(func(context.Context, string, string) (agent.Delivery, error) { return agent.Accepted, nil })
			close(releasePlan)
			return agent.Result{Text: "done"}, nil
		})
		s.Settings = autoGoalTestSettings
		h := agent.Hooks{Steering: func(send agent.SteerFunc) {
			if got, err := send(ctx, "s1", "extra instruction"); err != nil || got != agent.Accepted {
				t.Errorf("steer: %q %v", got, err)
			}
		}}
		plan := func(_ context.Context, _ domain.Settings, th domain.Thread, prompt string) usecase.DraftForTest {
			if th.Goal == "" {
				close(planStarted)
				<-releasePlan
				return usecase.DraftForTest{Goal: "Async goal", Calls: plannerTokens(5)}
			}
			return usecase.DraftForTest{Calls: plannerTokens(2)}
		}
		v, err := s.SendWithPlanner(ctx, autoRoot(), h, plan)
		if err != nil || v.Turn.Status != domain.Completed || v.Turn.GoalNotice != "Async goal" ||
			len(v.Turn.Steers) != 1 || v.Turn.Steers[0].Text != "extra instruction" || len(v.Turn.PlannerUsage) != 2 {
			t.Fatal(v, err)
		}
		view, err := s.Show(ctx, "root")
		if err != nil || len(view.Turns) != 1 || view.Turns[0].GoalNotice != "Async goal" ||
			len(view.Turns[0].Steers) != 1 || len(view.Turns[0].PlannerUsage) != 2 {
			t.Fatal(view, err)
		}
	})

	t.Run("planner_saving_does_not_block_steer_as_busy", func(t *testing.T) {
		ctx := t.Context()
		plannerSaving := make(chan struct{})
		releaseSave := make(chan struct{})
		steerResult := make(chan error, 1)
		var once sync.Once

		s := open(t, newStore(t), func(_ context.Context, _ agent.Request, h agent.Hooks) (agent.Result, error) {
			<-plannerSaving
			h.Steering(func(context.Context, string, string) (agent.Delivery, error) { return agent.Accepted, nil })
			if err := <-steerResult; err != nil {
				t.Errorf("steer failed: %v", err)
			}
			return agent.Result{Text: "done"}, nil
		})
		s.Settings = autoGoalTestSettings
		s.Conversation = blockingTurnStore{
			Conversation: s.Conversation,
			onSave: func(turn domain.Turn) {
				if turn.GoalNotice == "Async goal" && turn.Status == domain.Running {
					once.Do(func() {
						close(plannerSaving)
						<-releaseSave
					})
				}
			},
		}
		h := agent.Hooks{Steering: func(send agent.SteerFunc) {
			go func() {
				got, err := send(ctx, "s1", "concurrent steer")
				if err == nil && got != agent.Accepted {
					err = errors.New("unexpected delivery: " + string(got))
				}
				steerResult <- err
			}()
			close(releaseSave)
		}}
		plan := func(_ context.Context, _ domain.Settings, th domain.Thread, _ string) usecase.DraftForTest {
			if th.Goal == "" {
				return usecase.DraftForTest{Goal: "Async goal", Calls: plannerTokens(5)}
			}
			return usecase.DraftForTest{}
		}
		v, err := s.SendWithPlanner(ctx, autoRoot(), h, plan)
		if err != nil || v.Turn.Status != domain.Completed || v.Turn.GoalNotice != "Async goal" ||
			len(v.Turn.Steers) != 1 || v.Turn.Steers[0].Text != "concurrent steer" || len(v.Turn.PlannerUsage) != 1 {
			t.Fatal(v, err)
		}
		view, err := s.Show(ctx, "root")
		if err != nil || len(view.Turns) != 1 || view.Turns[0].GoalNotice != "Async goal" ||
			len(view.Turns[0].Steers) != 1 || len(view.Turns[0].PlannerUsage) != 1 {
			t.Fatal(view, err)
		}
	})

	t.Run("planner_waits_for_inflight_steer", func(t *testing.T) {
		ctx := t.Context()
		steerInSend := make(chan struct{})
		releaseSteer := make(chan struct{})
		planReturned := make(chan struct{})
		busyChecked := make(chan struct{})
		steerDone := make(chan error, 1)

		s := open(t, newStore(t), func(_ context.Context, _ agent.Request, h agent.Hooks) (agent.Result, error) {
			h.Steering(func(context.Context, string, string) (agent.Delivery, error) {
				close(steerInSend)
				<-releaseSteer
				return agent.Accepted, nil
			})
			<-planReturned
			<-busyChecked
			close(releaseSteer)
			if err := <-steerDone; err != nil {
				t.Errorf("steer failed: %v", err)
			}
			return agent.Result{Text: "done"}, nil
		})
		s.Settings = autoGoalTestSettings
		h := agent.Hooks{Steering: func(send agent.SteerFunc) {
			go func() {
				_, err := send(ctx, "s1", "first steer")
				steerDone <- err
			}()
			go func() {
				<-steerInSend
				if _, err := send(ctx, "s2", "second steer"); !errors.Is(err, usecase.ErrSteerBusy) {
					t.Errorf("expected ErrSteerBusy, got %v", err)
				}
				close(busyChecked)
			}()
		}}
		plan := func(_ context.Context, _ domain.Settings, th domain.Thread, _ string) usecase.DraftForTest {
			if th.Goal == "" {
				<-steerInSend
				defer close(planReturned)
				return usecase.DraftForTest{Goal: "Async goal", Calls: plannerTokens(6)}
			}
			return usecase.DraftForTest{}
		}
		v, err := s.SendWithPlanner(ctx, autoRoot(), h, plan)
		if err != nil || v.Turn.Status != domain.Completed || v.Turn.GoalNotice != "Async goal" ||
			len(v.Turn.Steers) != 1 || v.Turn.Steers[0].Text != "first steer" || len(v.Turn.PlannerUsage) != 1 {
			t.Fatal(v, err)
		}
		view, err := s.Show(ctx, "root")
		if err != nil || len(view.Turns) != 1 || view.Turns[0].GoalNotice != "Async goal" ||
			len(view.Turns[0].Steers) != 1 || len(view.Turns[0].PlannerUsage) != 1 {
			t.Fatal(view, err)
		}
	})
}

func TestAutoGoalChangedDuringPlanningKeepsRunAndUsage(t *testing.T) {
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
			t.Error(err)
		}
		return usecase.DraftForTest{Goal: "Stale", Calls: plannerTokens(11)}
	}
	v, err := s.SendWithPlanner(ctx, autoRoot(), agent.Hooks{
		Goal: func(string, string, uint64) { t.Error("unexpected goal notice") },
	}, plan)
	if err != nil || v.Turn.Status != domain.Completed || v.Turn.GoalNotice != "" || v.Turn.GoalRevision != 0 ||
		len(v.Turn.PlannerUsage) != 1 || v.Turn.PlannerUsage[0].Tokens != 11 {
		t.Fatal(v, err)
	}
	if th := readThread(t, s, "root"); th.Goal != "Newer" || th.GoalRevision != 1 {
		t.Fatal(th)
	}
	view, err := s.Show(ctx, "root")
	if err != nil || len(view.Turns) != 1 || len(view.Turns[0].PlannerUsage) != 1 || view.Turns[0].PlannerUsage[0].Tokens != 11 {
		t.Fatal(view, err)
	}
}

func TestAutoGoalCallbackNeverOverlapsText(t *testing.T) {
	t.Run("text_and_goal", func(t *testing.T) {
		ctx := t.Context()
		inText := make(chan struct{})
		releaseText := make(chan struct{})
		planReady := make(chan struct{})
		var active atomic.Int32
		var overlap atomic.Bool
		var goalCalled atomic.Bool

		s := open(t, newStore(t), func(_ context.Context, _ agent.Request, h agent.Hooks) (agent.Result, error) {
			go func() {
				<-planReady
				close(releaseText)
			}()
			h.Write("streaming")
			return agent.Result{Text: "streaming"}, nil
		})
		s.Settings = autoGoalTestSettings
		h := agent.Hooks{
			Text: func(string) {
				if active.Add(1) != 1 {
					overlap.Store(true)
				}
				close(inText)
				<-releaseText
				active.Add(-1)
			},
			Goal: func(string, string, uint64) {
				if active.Add(1) != 1 {
					overlap.Store(true)
				}
				goalCalled.Store(true)
				active.Add(-1)
			},
		}
		plan := func(context.Context, domain.Settings, domain.Thread, string) usecase.DraftForTest {
			<-inText
			defer close(planReady)
			return usecase.DraftForTest{Goal: "No overlap"}
		}
		v, err := s.SendWithPlanner(ctx, autoRoot(), h, plan)
		if err != nil || v.Turn.Status != domain.Completed || !goalCalled.Load() || overlap.Load() {
			t.Fatal(v, err, goalCalled.Load(), overlap.Load())
		}
	})

	t.Run("confirm_blocks_goal_not_steering", func(t *testing.T) {
		ctx := t.Context()
		inConfirm := make(chan struct{})
		releaseConfirm := make(chan struct{})
		steerDone := make(chan struct{})
		planReturned := make(chan struct{})
		var active atomic.Int32
		var overlap atomic.Bool
		var goalCalled atomic.Bool

		s := open(t, newStore(t), func(_ context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
			h.Steering(func(context.Context, string, string) (agent.Delivery, error) { return agent.Accepted, nil })
			if !h.Ask(r.Key, "edit", "details") {
				t.Error("expected approval")
			}
			return agent.Result{Text: "done"}, nil
		})
		s.Settings = autoGoalTestSettings
		h := agent.Hooks{
			Confirm: func(agent.Approval) agent.Decision {
				if active.Add(1) != 1 {
					overlap.Store(true)
				}
				close(inConfirm)
				<-releaseConfirm
				active.Add(-1)
				return agent.Decision{Allow: true}
			},
			Goal: func(string, string, uint64) {
				if active.Add(1) != 1 {
					overlap.Store(true)
				}
				goalCalled.Store(true)
				active.Add(-1)
			},
			Steering: func(send agent.SteerFunc) {
				go func() {
					<-inConfirm
					<-planReturned
					if got, err := send(ctx, "s1", "while confirming"); err != nil || got != agent.Accepted {
						t.Errorf("steer blocked or failed: %q %v", got, err)
					}
					close(steerDone)
					close(releaseConfirm)
				}()
			},
		}
		plan := func(_ context.Context, _ domain.Settings, th domain.Thread, _ string) usecase.DraftForTest {
			if th.Goal == "" {
				<-inConfirm
				defer close(planReturned)
				return usecase.DraftForTest{Goal: "Blocked notice"}
			}
			return usecase.DraftForTest{}
		}
		v, err := s.SendWithPlanner(ctx, autoRoot(), h, plan)
		<-steerDone
		if err != nil || v.Turn.Status != domain.Completed || !goalCalled.Load() || overlap.Load() || len(v.Turn.Steers) != 1 {
			t.Fatal(v, err, goalCalled.Load(), overlap.Load())
		}
	})
}

func TestAutoGoalEarlySteerReusedAndReplaced(t *testing.T) {
	t.Run("reused", func(t *testing.T) {
		ctx := t.Context()
		firstGoal := make(chan struct{})
		earlyStarted := make(chan struct{})
		releaseEarly := make(chan struct{})
		var calls atomic.Int32
		var revisions []uint64

		s := open(t, newStore(t), func(_ context.Context, _ agent.Request, h agent.Hooks) (agent.Result, error) {
			<-firstGoal
			h.Steering(func(_ context.Context, key, _ string) (agent.Delivery, error) {
				if key == "rej" {
					return agent.Rejected, nil
				}
				return agent.Accepted, nil
			})
			<-earlyStarted
			// Driver returns while early steer planner is still in flight.
			go close(releaseEarly)
			return agent.Result{Text: "done"}, nil
		})
		s.Settings = autoGoalTestSettings
		h := agent.Hooks{
			Goal: func(notice, reason string, rev uint64) {
				revisions = append(revisions, rev)
				if rev == 1 {
					close(firstGoal)
				}
			},
			Steering: func(send agent.SteerFunc) {
				if got, err := send(ctx, "acc", "Switch to lexer"); err != nil || got != agent.Accepted {
					t.Errorf("acc: %q %v", got, err)
				}
				if got, err := send(ctx, "rej", "Ignored steer"); err != nil || got != agent.Rejected {
					t.Errorf("rej: %q %v", got, err)
				}
			},
		}
		plan := func(_ context.Context, _ domain.Settings, th domain.Thread, prompt string) usecase.DraftForTest {
			calls.Add(1)
			if th.Goal == "" {
				return usecase.DraftForTest{Goal: "Original", Calls: plannerTokens(5)}
			}
			if prompt != "Switch to lexer" {
				t.Errorf("unexpected steer prompt: %q", prompt)
			}
			close(earlyStarted)
			<-releaseEarly
			return usecase.DraftForTest{Goal: "Ship the lexer", Reason: "Switched", Calls: plannerTokens(7)}
		}
		v, err := s.SendWithPlanner(ctx, autoRoot(), h, plan)
		if err != nil || v.Turn.Status != domain.Completed || calls.Load() != 2 ||
			v.Turn.GoalNotice != "Ship the lexer" || v.Turn.GoalReason != "Switched" || v.Turn.GoalRevision != 2 ||
			len(v.Turn.PlannerUsage) != 2 || v.Turn.PlannerUsage[0].Tokens != 5 || v.Turn.PlannerUsage[1].Tokens != 7 {
			t.Fatal(v, err, calls.Load())
		}
		if len(revisions) != 2 || revisions[0] != 1 || revisions[1] != 2 {
			t.Fatal(revisions)
		}
	})

	t.Run("replaced_after_later_steer", func(t *testing.T) {
		ctx := t.Context()
		firstGoal := make(chan struct{})
		earlyDone := make(chan struct{})
		var calls atomic.Int32
		var prompts []string
		var mu sync.Mutex

		s := open(t, newStore(t), func(_ context.Context, _ agent.Request, h agent.Hooks) (agent.Result, error) {
			<-firstGoal
			h.Steering(func(_ context.Context, key, _ string) (agent.Delivery, error) {
				if key == "s2" {
					return agent.Queued, nil
				}
				return agent.Accepted, nil
			})
			return agent.Result{Text: "done"}, nil
		})
		s.Settings = autoGoalTestSettings
		h := agent.Hooks{
			Goal: func(_ string, _ string, rev uint64) {
				if rev == 1 {
					close(firstGoal)
				}
			},
			Steering: func(send agent.SteerFunc) {
				if got, err := send(ctx, "s1", "First change"); err != nil || got != agent.Accepted {
					t.Errorf("s1: %q %v", got, err)
				}
				<-earlyDone
				if got, err := send(ctx, "s2", "Second change"); err != nil || got != agent.Queued {
					t.Errorf("s2: %q %v", got, err)
				}
				if got, err := send(ctx, "s3", "Third change"); err != nil || got != agent.Accepted {
					t.Errorf("s3: %q %v", got, err)
				}
			},
		}
		plan := func(_ context.Context, _ domain.Settings, th domain.Thread, prompt string) usecase.DraftForTest {
			n := calls.Add(1)
			if th.Goal == "" {
				return usecase.DraftForTest{Goal: "Original", Calls: plannerTokens(5)}
			}
			mu.Lock()
			prompts = append(prompts, prompt)
			mu.Unlock()
			if n == 2 {
				defer close(earlyDone)
				return usecase.DraftForTest{Goal: "Early draft", Reason: "First only", Calls: plannerTokens(7)}
			}
			return usecase.DraftForTest{Goal: "Final draft", Reason: "All steers", Calls: plannerTokens(9)}
		}
		v, err := s.SendWithPlanner(ctx, autoRoot(), h, plan)
		if err != nil || v.Turn.Status != domain.Completed || calls.Load() != 3 ||
			v.Turn.GoalNotice != "Final draft" || v.Turn.GoalReason != "All steers" || v.Turn.GoalRevision != 2 ||
			len(v.Turn.PlannerUsage) != 3 || v.Turn.PlannerUsage[0].Tokens != 5 || v.Turn.PlannerUsage[1].Tokens != 7 || v.Turn.PlannerUsage[2].Tokens != 9 {
			t.Fatal(v, err, calls.Load())
		}
		want := []string{"First change", strings.Join([]string{"First change", "Second change", "Third change"}, "\n")}
		if len(prompts) != 2 || prompts[0] != want[0] || prompts[1] != want[1] {
			t.Fatalf("prompts=%q want=%q", prompts, want)
		}
	})

	t.Run("outdated_draft_is_cancelled", func(t *testing.T) {
		ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
		defer stop()
		firstGoal, earlyStarted, cancelled := make(chan struct{}), make(chan struct{}), make(chan struct{})
		s := open(t, newStore(t), func(_ context.Context, _ agent.Request, h agent.Hooks) (agent.Result, error) {
			<-firstGoal
			h.Steering(func(context.Context, string, string) (agent.Delivery, error) { return agent.Accepted, nil })
			<-cancelled // while this run goes on
			return agent.Result{Text: "done"}, nil
		})
		s.Settings = autoGoalTestSettings
		h := agent.Hooks{
			Goal: func(_, _ string, rev uint64) {
				if rev == 1 {
					close(firstGoal)
				}
			},
			Steering: func(send agent.SteerFunc) {
				for _, key := range []string{"s1", "s2"} {
					if got, err := send(ctx, key, "Change "+key); err != nil || got != agent.Accepted {
						t.Errorf("%s: %q %v", key, got, err)
					}
					<-earlyStarted
				}
			},
		}
		plan := func(call context.Context, _ domain.Settings, th domain.Thread, prompt string) usecase.DraftForTest {
			switch {
			case th.Goal == "":
				return usecase.DraftForTest{Goal: "Original"}
			case prompt == "Change s1":
				close(earlyStarted)
				<-call.Done() // a slow model
				close(cancelled)
				return usecase.DraftForTest{Goal: "Outdated", Reason: "First only", Calls: plannerTokens(7)}
			}
			return usecase.DraftForTest{Goal: "Final draft", Reason: "All steers", Calls: plannerTokens(9)}
		}
		v, err := s.SendWithPlanner(ctx, autoRoot(), h, plan)
		if err != nil || ctx.Err() != nil || v.Turn.Status != domain.Completed || v.Turn.GoalNotice != "Final draft" || len(v.Turn.PlannerUsage) != 2 {
			t.Fatal(v, err, ctx.Err())
		}
	})

	t.Run("steer_before_opening_finishes", func(t *testing.T) {
		ctx := t.Context()
		steerDelivered := make(chan struct{})
		earlyStarted := make(chan struct{})
		var calls atomic.Int32

		s := open(t, newStore(t), func(_ context.Context, _ agent.Request, h agent.Hooks) (agent.Result, error) {
			h.Steering(func(context.Context, string, string) (agent.Delivery, error) { return agent.Accepted, nil })
			close(steerDelivered)
			<-earlyStarted
			return agent.Result{Text: "done"}, nil
		})
		s.Settings = autoGoalTestSettings
		h := agent.Hooks{
			Steering: func(send agent.SteerFunc) {
				if got, err := send(ctx, "s1", "Early steer"); err != nil || got != agent.Accepted {
					t.Errorf("s1: %q %v", got, err)
				}
			},
		}
		plan := func(_ context.Context, _ domain.Settings, th domain.Thread, prompt string) usecase.DraftForTest {
			calls.Add(1)
			if th.Goal == "" {
				<-steerDelivered
				return usecase.DraftForTest{Goal: "Original", Calls: plannerTokens(5)}
			}
			if prompt != "Early steer" {
				t.Errorf("unexpected prompt: %q", prompt)
			}
			close(earlyStarted)
			return usecase.DraftForTest{Goal: "Revised early", Reason: "Steered", Calls: plannerTokens(8)}
		}
		v, err := s.SendWithPlanner(ctx, autoRoot(), h, plan)
		if err != nil || v.Turn.Status != domain.Completed || calls.Load() != 2 ||
			v.Turn.GoalNotice != "Revised early" || v.Turn.GoalRevision != 2 || len(v.Turn.PlannerUsage) != 2 {
			t.Fatal(v, err, calls.Load())
		}
	})
}
