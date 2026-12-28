package workflows

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/infra/automation"
	"github.com/Koki-Taniguchi/hive/internal/infra/journal"
	"github.com/Koki-Taniguchi/hive/internal/infra/private"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
	"github.com/Koki-Taniguchi/hive/internal/workflow"
)

type agentFunc func(context.Context) (agent.Result, error)

func (f agentFunc) Run(ctx context.Context, _ agent.Request, _ agent.Hooks) (agent.Result, error) {
	return f(ctx)
}

func (f agentFunc) Resolve(_, model string) (agent.Connection, error) {
	return agent.Connection{Driver: f, Resumable: true, Target: policy.Target{Provider: "fake", Model: model}}, nil
}

// agentRunner sends agent steps through a real journal.
func agentRunner(t *testing.T, work agentFunc) Runner {
	t.Helper()
	runner, _ := processOf(t, filepath.Join(t.TempDir(), "hive"), work)
	return runner
}

func processOf(t *testing.T, home string, work agentFunc) (Runner, *journal.DB) {
	t.Helper()
	db, err := journal.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return Runner{Store: NewStore(home), Dispatch: automation.HostDispatcher{Host: host.New(host.Bind(&usecase.Service{
		Tx: db, Locks: db, Threads: db, Conversation: db, Receipts: db,
		Sessions: db, Outbox: db, Queues: db, Memories: db, Agents: work, Now: time.Now,
	}))}}, db
}

func agentStep(id string) workflow.Step {
	return workflow.Step{ID: id, Kind: workflow.StepAgent, Prompt: "do " + id, OutputKey: id}
}

func recoverRuns(t *testing.T, r Runner) {
	t.Helper()
	if _, err := r.RecoverInterrupted(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestCrashBeforeTheResultDoesNotRunTheTurnAgain(t *testing.T) {
	var runner Runner
	var file string
	var saved []byte
	turns := 0
	runner = agentRunner(t, func(context.Context) (agent.Result, error) {
		if turns++; turns == 1 {
			var err error
			if saved, err = os.ReadFile(file); err != nil {
				t.Error(err)
			}
		}
		return agent.Result{Text: fmt.Sprint("answer ", turns)}, nil
	})
	file = filepath.Join(runner.Store.store.Dir, runsFile)
	def := steps(t, runner.Store, agentStep("one"), agentStep("two"))
	if _, err := runner.Start(t.Context(), def.ID, "", nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, saved, 0600); err != nil { // as if hive died before the save
		t.Fatal(err)
	}
	recoverRuns(t, runner)
	run := onlyRun(t, runner.Store)
	if turns != 2 || run.Status != workflow.RunCompleted || !strings.Contains(fmt.Sprint(run.State["one"]), "answer 1") {
		t.Fatalf("%d turns for two steps: %+v", turns, run)
	}
}

func TestFailedTurnFailsTheStep(t *testing.T) {
	turns := 0
	runner := agentRunner(t, func(context.Context) (agent.Result, error) {
		if turns++; turns < 3 {
			return agent.Result{}, errors.New("the provider refused")
		}
		return agent.Result{Text: "done"}, nil
	})
	step := agentStep("one")
	step.Retries = 1
	def := steps(t, runner.Store, step, agentStep("two"))
	run, err := runner.Start(t.Context(), def.ID, "", nil)
	if err != nil || turns != 2 || run.Status != workflow.RunFailed || run.CurrentStep != 0 || !strings.Contains(run.LastError, "attempt 2: the provider refused") {
		t.Fatalf("%d turns, %v: %+v", turns, err, run)
	}
	if _, ok := run.State["one"]; ok || !strings.Contains(fmt.Sprint(run.StepRuns[1].Output), run.ID+"_one_2") {
		t.Errorf("the failed attempt has to name its conversation: %+v", run)
	}
}

// Nobody knows what an interrupted turn has changed. Only the retries of the
// step allow another one.
func TestInterruptedTurnCountsAsAnAttempt(t *testing.T) {
	for retries, want := range []workflow.RunStatus{workflow.RunFailed, workflow.RunCompleted} {
		ctx, stop := context.WithCancel(t.Context())
		turns := 0
		runner := agentRunner(t, func(run context.Context) (agent.Result, error) {
			if turns++; turns == 1 {
				stop()
				return agent.Result{}, run.Err()
			}
			return agent.Result{Text: "done"}, nil
		})
		step := agentStep("one")
		step.Retries = retries
		def := steps(t, runner.Store, step)
		if _, err := runner.Start(ctx, def.ID, "", nil); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if run := onlyRun(t, runner.Store); run.Status != workflow.RunRunning || len(run.StepRuns) != 0 {
			t.Fatalf("a server that stops saved a result: %+v", run)
		}
		recoverRuns(t, runner)
		if run := onlyRun(t, runner.Store); run.Status != want || turns != retries+1 || run.StepRuns[0].Status != workflow.RunFailed {
			t.Errorf("%d retries: %d turns, %+v", retries, turns, run)
		}
	}
}

// Another attempt must not start next to a turn that is still running.
func TestRunnerWaitsForARunningTurn(t *testing.T) {
	store := NewStore(t.TempDir())
	step := agentStep("one")
	step.Retries = 3
	def := steps(t, store, step)
	ctx, stop := context.WithCancel(t.Context())
	var keys []string
	runner := Runner{Store: store, Dispatch: dispatchFunc(func(req automation.DispatchRequest) (automation.DispatchResult, error) {
		if keys = append(keys, req.Key); len(keys) == 1 {
			stop()
		}
		return automation.DispatchResult{Running: len(keys) < 3}, nil
	})}
	if _, err := runner.Start(ctx, def.ID, "", nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if run := onlyRun(t, store); run.Status != workflow.RunRunning || len(run.StepRuns) != 0 {
		t.Fatalf("%+v", run)
	}
	recoverRuns(t, runner)
	if run := onlyRun(t, store); run.Status != workflow.RunCompleted || len(run.StepRuns) != 1 || len(keys) != 3 || keys[0] != keys[1] || keys[1] != keys[2] {
		t.Fatalf("%v %+v", keys, run)
	}
}

// The server began while the process of the turn was alive, so that its own
// recovery left the turn alone.
func TestTurnOfADeadProcessIsAFailedAttempt(t *testing.T) {
	home := filepath.Join(t.TempDir(), "hive")
	ctx, die := context.WithCancel(t.Context())
	var db *journal.DB
	runner, db := processOf(t, home, func(context.Context) (agent.Result, error) {
		die()
		db.Close()
		return agent.Result{Text: "lost"}, nil
	})
	step := agentStep("one")
	step.Retries = 1
	def := steps(t, runner.Store, step)
	if _, err := runner.Start(ctx, def.ID, "", nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	server, _ := processOf(t, home, func(context.Context) (agent.Result, error) { return agent.Result{Text: "done"}, nil })
	soon, stop := context.WithTimeout(t.Context(), 10*lookInterval)
	defer stop()
	if _, err := server.RecoverInterrupted(soon); err != nil {
		t.Fatal(err)
	}
	if run := onlyRun(t, server.Store); run.Status != workflow.RunCompleted || len(run.StepRuns) != 2 || !strings.Contains(run.StepRuns[0].Error, "provider process lost") {
		t.Fatalf("%+v", run)
	}
}

type lostServer struct{}

func (lostServer) Call(context.Context, host.Request, host.Events) (host.Response, error) {
	return host.Response{}, fmt.Errorf("%w: unexpected EOF", host.ErrLost)
}

// The turn may still be running on the server.
func TestLostConnectionLeavesTheStepOpen(t *testing.T) {
	store := NewStore(t.TempDir())
	step := agentStep("one")
	step.Retries = 3
	def := steps(t, store, step)
	runner := Runner{Store: store, Dispatch: automation.HostDispatcher{Host: lostServer{}}}
	run, err := runner.Start(t.Context(), def.ID, "", nil)
	if !errors.Is(err, host.ErrLost) {
		t.Fatal(err)
	}
	// It said that the turn is running and is gone when it is asked again.
	gone, asked := errors.New("no server"), 0
	runner.Dispatch = dispatchFunc(func(automation.DispatchRequest) (automation.DispatchResult, error) {
		if asked++; asked == 1 {
			return automation.DispatchResult{Running: true}, nil
		}
		return automation.DispatchResult{}, gone
	})
	if _, err := runner.Advance(t.Context(), run.ID); !errors.Is(err, gone) {
		t.Fatal(err)
	}
	if run := onlyRun(t, store); run.Status != workflow.RunRunning || len(run.StepRuns) != 0 {
		t.Fatalf("%+v", run)
	}
}

type dispatchFunc func(automation.DispatchRequest) (automation.DispatchResult, error)

func (f dispatchFunc) Dispatch(_ context.Context, req automation.DispatchRequest) (automation.DispatchResult, error) {
	return f(req)
}

func TestServerTakesOverOnlyWhenTheRunnerStops(t *testing.T) {
	for _, stops := range []bool{false, true} {
		store := NewStore(t.TempDir())
		def := steps(t, store, workflow.Step{ID: "one", Kind: workflow.StepCode, Command: "one"})
		ctx, stop := context.WithCancel(t.Context())
		var ran, now atomic.Int32
		var server sync.WaitGroup
		runner := Runner{Store: store}
		runner.ExecCode = func(ctx context.Context, _, _ string, _ []string, _ []byte) ([]byte, error) {
			if now.Add(1) != 1 {
				t.Error("two runners at the same time")
			}
			defer now.Add(-1)
			if ran.Add(1) == 1 {
				server.Go(func() { recoverRuns(t, Runner{Store: store, ExecCode: runner.ExecCode}) })
				time.Sleep(lookInterval / 5)
				if stops {
					stop()
				}
			}
			return nil, ctx.Err()
		}
		_, err := runner.Start(ctx, def.ID, "", nil)
		server.Wait()
		want := int32(1)
		if stops {
			want = 2
		}
		if run := onlyRun(t, store); run.Status != workflow.RunCompleted || ran.Load() != want || stops != errors.Is(err, context.Canceled) {
			t.Errorf("the step ran %d times: %+v %v", ran.Load(), run, err)
		}
		stop()
	}
}

func TestRecoveryDoesNotWaitForOneRun(t *testing.T) {
	store := NewStore(t.TempDir())
	def := steps(t, store, workflow.Step{ID: "one", Kind: workflow.StepCode, Command: "one"})
	def.MaxConcurrency = 2
	for _, id := range []string{"taken", "free"} {
		if _, err := store.AddRun(t.Context(), def.ID, func(active int) (workflow.Run, error) {
			return workflow.StartRun(def, id, "", nil, active, time.Now())
		}); err != nil {
			t.Fatal(err)
		}
	}
	release, err := store.claim("taken")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	runner := Runner{Store: store, ExecCode: func(context.Context, string, string, []string, []byte) ([]byte, error) { return nil, nil }}
	ctx, stop := context.WithCancel(t.Context())
	var server sync.WaitGroup
	server.Go(func() { _, _ = runner.RecoverInterrupted(ctx) })
	time.Sleep(lookInterval)
	stop()
	server.Wait()
	for id, want := range map[string]workflow.RunStatus{"taken": workflow.RunPending, "free": workflow.RunCompleted} {
		if run, _, err := store.GetRun(id); err != nil || run.Status != want {
			t.Errorf("%s: %+v %v", id, run, err)
		}
	}
}

// checkedContext calls hook whenever its owner asks whether to stop.
type checkedContext struct {
	context.Context
	hook func()
}

func (c checkedContext) Err() error {
	c.hook()
	return c.Context.Err()
}

// The approval comes after the runner saw the approval step and before it lets
// go of the run, and then the runner is stopped.
func TestApprovalIsNotLostWhenTheRunnerLetsGo(t *testing.T) {
	store := NewStore(t.TempDir())
	def := steps(t, store, workflow.Step{ID: "one", Kind: workflow.StepCode, Command: "one"},
		workflow.Step{ID: "gate", Kind: workflow.StepApproval, Question: "ok?"},
		workflow.Step{ID: "two", Kind: workflow.StepCode, Command: "two"})
	var ran []string
	runner := Runner{Store: store, ExecCode: func(_ context.Context, _, command string, _ []string, _ []byte) ([]byte, error) {
		ran = append(ran, command)
		return nil, nil
	}}
	stopping, stop := context.WithCancel(t.Context())
	var approval sync.WaitGroup
	var approved workflow.Run
	ctx := checkedContext{stopping, func() {
		status := func() workflow.Run {
			runs, err := store.ListRuns("")
			if err != nil || len(runs) == 0 {
				return workflow.Run{}
			}
			return runs[0]
		}
		run := status()
		if run.Status != workflow.RunWaitingApproval {
			return
		}
		approval.Go(func() {
			var err error
			if approved, err = runner.Approve(t.Context(), run.ID, true, "go"); err != nil {
				t.Error(err)
			}
		})
		for status().Status == workflow.RunWaitingApproval {
			time.Sleep(time.Millisecond)
		}
		time.Sleep(lookInterval / 5) // the approving side finds the run taken
		stop()
	}}
	if _, err := runner.Start(ctx, def.ID, "", nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	approval.Wait()
	if approved.Status != workflow.RunCompleted || strings.Join(ran, " ") != "one two" {
		t.Fatalf("ran %v: %+v", ran, approved)
	}
}

func TestStartsAtTheSameTimeShareTheLimit(t *testing.T) {
	store := NewStore(t.TempDir())
	def := steps(t, store, workflow.Step{ID: "one", Kind: workflow.StepApproval, Question: "ok?"})
	def.MaxConcurrency = 2
	if _, err := store.SaveDefinition(t.Context(), def, time.Now()); err != nil {
		t.Fatal(err)
	}
	var started atomic.Int32
	var all sync.WaitGroup
	for range 8 {
		all.Go(func() {
			_, err := Runner{Store: store}.Start(t.Context(), def.ID, "", nil)
			if err == nil {
				started.Add(1)
			} else if !errors.Is(err, workflow.ErrConcurrencyLimit) {
				t.Error(err)
			}
		})
	}
	all.Wait()
	if runs, err := store.ListRuns(def.ID); err != nil || len(runs) != 2 || started.Load() != 2 {
		t.Fatal(len(runs), started.Load(), err)
	}
}

// The list has room for some finished runs. An unfinished one is still needed.
func TestUnfinishedRunsAreNotDropped(t *testing.T) {
	store := NewStore(t.TempDir())
	full := runsDoc{Runs: []workflow.Run{{ID: "waiting", Status: workflow.RunWaitingApproval}}}
	for i := range maxSavedRuns - 1 {
		full.Runs = append(full.Runs, workflow.Run{ID: fmt.Sprint("run", i), Status: workflow.RunFailed})
	}
	err := store.store.Locked(t.Context(), runsFile, func(d private.Document) error { return d.Write(full) })
	if err == nil {
		_, err = store.AddRun(t.Context(), "wf", func(int) (workflow.Run, error) { return workflow.Run{ID: "new"}, nil })
	}
	if err != nil {
		t.Fatal(err)
	}
	runs, err := store.ListRuns("")
	if err != nil || len(runs) != maxSavedRuns {
		t.Fatal(len(runs), err)
	}
	for id, want := range map[string]bool{"waiting": true, "run0": false, "run1": true, "new": true} {
		if _, ok, err := store.GetRun(id); ok != want || err != nil {
			t.Errorf("%s is saved: %t %v", id, ok, err)
		}
	}
}
