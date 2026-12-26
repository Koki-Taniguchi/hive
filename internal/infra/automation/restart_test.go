package automation

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/infra/journal"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/schedule"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

type dispatchFunc func(context.Context, DispatchRequest) (DispatchResult, error)

func (f dispatchFunc) Dispatch(ctx context.Context, req DispatchRequest) (DispatchResult, error) {
	return f(ctx, req)
}

type countingAgent struct{ runs int }

func (a *countingAgent) Run(context.Context, agent.Request, agent.Hooks) (agent.Result, error) {
	a.runs++
	return agent.Result{Text: "done"}, nil
}

func (a *countingAgent) Resolve(_, model string) (agent.Connection, error) {
	return agent.Connection{Driver: a, Resumable: true, Target: policy.Target{Provider: "fake", Model: model}}, nil
}

var slot = time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)

func createTask(t *testing.T, store ScheduleStore, task schedule.Task) schedule.Task {
	t.Helper()
	task.Name, task.Project, task.Prompt = "task", "/work/hive", "check"
	task, err := store.Create(t.Context(), task, slot.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func tick(t *testing.T, s *Scheduler, ctx context.Context) {
	t.Helper()
	if _, err := s.Tick(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestShutdownAfterDispatchKeepsTheOutcome(t *testing.T) {
	store := NewScheduleStore(t.TempDir())
	task := createTask(t, store, schedule.Task{Kind: schedule.KindOnce, RunAt: slot})
	ctx, stop := context.WithCancel(t.Context())
	runs := 0
	s := &Scheduler{Store: store, Now: func() time.Time { return slot.Add(time.Second) }, Dispatch: dispatchFunc(
		func(context.Context, DispatchRequest) (DispatchResult, error) {
			runs++
			stop()
			return DispatchResult{ThreadID: "thr", Reply: "ok"}, nil
		})}
	tick(t, s, ctx)
	got, _, err := store.Get(task.ID)
	if err != nil || !got.NextRun.IsZero() || got.LastStatus != schedule.StatusOK {
		t.Error("outcome lost", got.LastStatus, got.NextRun, err)
	}
	tick(t, s, t.Context())
	if runs != 1 {
		t.Errorf("the one-shot task ran %d times", runs)
	}
}

func TestShutdownBeforeDispatchKeepsTheSlot(t *testing.T) {
	store := NewScheduleStore(t.TempDir())
	task := createTask(t, store, schedule.Task{Kind: schedule.KindOnce, RunAt: slot})
	ctx, stop := context.WithCancel(t.Context())
	var keys []string
	s := &Scheduler{Store: store, Now: func() time.Time { return slot.Add(time.Second) }, Dispatch: dispatchFunc(
		func(run context.Context, req DispatchRequest) (DispatchResult, error) {
			keys = append(keys, req.Key)
			stop()
			return DispatchResult{}, run.Err()
		})}
	tick(t, s, ctx)
	if got, _, err := store.Get(task.ID); err != nil || !got.NextRun.Equal(slot) || got.RunCount != 0 {
		t.Fatal("a run that never started was counted", got, err)
	}
	tick(t, s, t.Context())
	if len(keys) != 2 || keys[0] != keys[1] {
		t.Error("the second try needs the key of the first one", keys)
	}
}

func TestCrashBeforeTheOutcomeDoesNotRunTheSlotAgain(t *testing.T) {
	home := filepath.Join(t.TempDir(), "hive")
	db, err := journal.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	work := &countingAgent{}
	open := func() *host.Local {
		api := host.NewServer(t.Context(), host.Bind(&usecase.Service{Tx: db, Locks: db, Threads: db, Conversation: db, Receipts: db, Sessions: db, Outbox: db, Queues: db, Memories: db, Agents: work, Now: time.Now}), nil)
		t.Cleanup(func() { api.Close() })
		return api
	}
	store := NewScheduleStore(home)
	task := createTask(t, store, schedule.Task{Kind: schedule.KindOnce, RunAt: slot})
	file := filepath.Join(home, "userdata", schedulesFile)
	saved, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	now := slot.Add(time.Second)
	s := &Scheduler{Store: store, Now: func() time.Time { return now }, Dispatch: HostDispatcher{Host: open()}}
	tick(t, s, t.Context())
	if err := os.WriteFile(file, saved, 0600); err != nil { // as if hive died before the save
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	s.Dispatch = HostDispatcher{Host: open()}
	tick(t, s, t.Context())
	if work.runs != 1 {
		t.Errorf("the agent ran %d times for one slot", work.runs)
	}
	got, _, err := store.Get(task.ID)
	if err != nil || !got.NextRun.IsZero() || got.LastThread == "" {
		t.Error("the replay must settle the task", got, err)
	}
	// A run on request is always a new one, even in the same instant.
	for range 2 {
		if _, _, err := s.RunNow(t.Context(), task.ID); err != nil {
			t.Fatal(err)
		}
	}
	if work.runs != 3 {
		t.Errorf("runs on request were not independent: %d", work.runs)
	}
	if threads, err := open().Call(t.Context(), host.Request{Op: host.List}, host.Events{}); err != nil || len(threads.Threads) != 3 || threads.Threads[0].Active != "" {
		t.Error(threads.Threads, err)
	}
}

func TestClockStepDoesNotRepeatARun(t *testing.T) {
	store := NewScheduleStore(t.TempDir())
	task := createTask(t, store, schedule.Task{Kind: schedule.KindCron, Cron: "0 9 * * *"})
	now := slot
	s := &Scheduler{Store: store, Now: func() time.Time { return now }, Dispatch: dispatchFunc(
		func(context.Context, DispatchRequest) (DispatchResult, error) {
			now = now.Add(-2 * time.Minute)
			return DispatchResult{ThreadID: "thr"}, nil
		})}
	tick(t, s, t.Context())
	if got, _, err := store.Get(task.ID); err != nil || !got.NextRun.Equal(slot.AddDate(0, 0, 1)) {
		t.Fatal(got.NextRun, err)
	}
}

func TestFreshSessionRetryKeepsFinishedTurnInContext(t *testing.T) {
	home := filepath.Join(t.TempDir(), "hive")
	db, err := journal.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	work := &countingAgent{}
	open := func() *host.Local {
		return host.New(host.Bind(&usecase.Service{
			Tx: db, Locks: db, Threads: db, Conversation: db, Receipts: db,
			Sessions: db, Outbox: db, Queues: db, Memories: db, Agents: work, Now: time.Now,
		}))
	}
	store := NewScheduleStore(home)
	task := createTask(t, store, schedule.Task{
		Kind:            schedule.KindInterval,
		IntervalSeconds: 60,
		Target:          schedule.TargetFreshSession,
		NextRun:         slot,
	})
	now := slot.Add(time.Second)
	s := &Scheduler{Store: store, Now: func() time.Time { return now }, Dispatch: HostDispatcher{Host: open()}}

	// First run creates and binds the thread (epoch 1, 1 turn).
	tick(t, s, t.Context())
	got, _, err := store.Get(task.ID)
	if err != nil || got.ThreadID == "" {
		t.Fatalf("first run did not bind thread: %+v err=%v", got, err)
	}

	// Snapshot schedules.json before the second slot runs on the bound thread.
	file := filepath.Join(home, "userdata", schedulesFile)
	saved, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}

	// Second slot clears to epoch 2 and records 1 turn.
	now = got.NextRun.Add(time.Second)
	tick(t, s, t.Context())
	api := open()
	ctxRes, err := api.Call(t.Context(), host.Request{Op: host.Context, Thread: got.ThreadID}, host.Events{})
	if err != nil {
		t.Fatal(err)
	}
	if ctxRes.Timeline.Thread.Epoch != 2 || len(ctxRes.Timeline.Turns) != 1 {
		t.Fatalf("after first attempt: epoch=%d turns=%d, want epoch=2 turns=1", ctxRes.Timeline.Thread.Epoch, len(ctxRes.Timeline.Turns))
	}

	// Simulate crash before schedules.json was saved, then retry the same slot.
	if err := os.WriteFile(file, saved, 0600); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	s.Dispatch = HostDispatcher{Host: open()}
	tick(t, s, t.Context())

	if work.runs != 2 {
		t.Fatalf("agent ran %d times, want 2", work.runs)
	}
	ctxRes, err = open().Call(t.Context(), host.Request{Op: host.Context, Thread: got.ThreadID}, host.Events{})
	if err != nil {
		t.Fatal(err)
	}
	if ctxRes.Timeline.Thread.Epoch != 2 || len(ctxRes.Timeline.Turns) != 1 {
		t.Fatalf("after retry: epoch=%d turns=%d, want epoch=2 turns=1", ctxRes.Timeline.Thread.Epoch, len(ctxRes.Timeline.Turns))
	}
}

func TestRetryFindsTheThreadOfItsFirstTry(t *testing.T) {
	home := filepath.Join(t.TempDir(), "hive")
	db, err := journal.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	work := &countingAgent{}
	api := host.New(host.Bind(&usecase.Service{
		Tx: db, Locks: db, Threads: db, Conversation: db, Receipts: db,
		Sessions: db, Outbox: db, Queues: db, Memories: db, Agents: work, Now: time.Now,
	}))
	d := HostDispatcher{Host: api}
	for _, fresh := range []bool{true, false} {
		first := DispatchRequest{Project: "/work/hive", Prompt: "first", Key: fmt.Sprint("first", fresh), FreshSession: fresh}
		other := DispatchRequest{Project: "/work/hive", Prompt: "other", Key: fmt.Sprint("other", fresh), FreshSession: fresh}
		one, err := d.Dispatch(t.Context(), first)
		if err != nil {
			t.Fatal(err)
		}
		two, err := d.Dispatch(t.Context(), other)
		if err != nil {
			t.Fatal(err)
		}
		runs := work.runs
		first.ThreadID = two.ThreadID // bound before the outcome of the first try was saved
		again, err := d.Dispatch(t.Context(), first)
		if err != nil || again.ThreadID != one.ThreadID || again.Reply != "done" || work.runs != runs {
			t.Errorf("fresh %t: %+v %v, %d more runs", fresh, again, err, work.runs-runs)
		}
		res, err := api.Call(t.Context(), host.Request{Op: host.Context, Thread: two.ThreadID}, host.Events{})
		if err != nil || res.Timeline.Thread.Epoch != 1 || len(res.Timeline.Turns) != 1 {
			t.Errorf("fresh %t: the other conversation changed: %+v %v", fresh, res.Timeline, err)
		}
	}
}
