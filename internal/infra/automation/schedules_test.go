package automation

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/schedule"
)

type fakeDispatcher struct {
	reqs []DispatchRequest
	res  DispatchResult
	err  error
}

func (f *fakeDispatcher) Dispatch(_ context.Context, req DispatchRequest) (DispatchResult, error) {
	f.reqs = append(f.reqs, req)
	return f.res, f.err
}

func TestScheduleStoreAndScheduler(t *testing.T) {
	home := t.TempDir()
	store := NewScheduleStore(home)
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

	created, err := store.Create(context.Background(), schedule.Task{
		Name:            "Nightly review",
		Project:         "/work/hive",
		Prompt:          "Audit recent commits",
		Kind:            schedule.KindInterval,
		IntervalSeconds: 60,
		Target:          schedule.TargetFreshSession,
		Delivery:        schedule.DeliverySteerOrStart,
		SilentSettle:    true,
		NextRun:         now.Add(-time.Second),
	}, now)
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	if created.ID == "" {
		t.Fatal("expected generated schedule ID")
	}

	list, err := store.List()
	if err != nil || len(list) != 1 {
		t.Fatalf("List() = (%d, %v), want 1", len(list), err)
	}

	disp := &fakeDispatcher{res: DispatchResult{ThreadID: "thr-1", Reply: ""}}
	notified := 0
	sched := &Scheduler{
		Store:    store,
		Dispatch: disp,
		Now:      func() time.Time { return now },
		OnNotify: func(schedule.Task, DispatchResult, error) { notified++ },
	}

	// First tick: reply-less success settles silently (notified stays 0) and binds ThreadID.
	ran, err := sched.Tick(context.Background())
	if err != nil || ran != 1 {
		t.Fatalf("Tick() = (%d, %v), want (1, nil)", ran, err)
	}
	if notified != 0 {
		t.Fatalf("expected silent settle without notify, got %d", notified)
	}
	got, ok, err := store.Get(created.ID)
	if err != nil || !ok || got.LastStatus != schedule.StatusSilentSettled || got.ThreadID != "thr-1" {
		t.Fatalf("unexpected task after silent tick: %+v ok=%v err=%v", got, ok, err)
	}

	// RunNow with a reply triggers notification and passes FreshSession + ThreadID.
	disp.res = DispatchResult{ThreadID: "thr-1", Reply: "Found 1 bug"}
	updated, res, err := sched.RunNow(context.Background(), created.ID)
	if err != nil || res.Reply != "Found 1 bug" || updated.LastStatus != schedule.StatusOK || notified != 1 {
		t.Fatalf("RunNow unexpected: task=%+v res=%+v err=%v notified=%d", updated, res, err, notified)
	}
	if len(disp.reqs) != 2 || disp.reqs[1].ThreadID != "thr-1" || !disp.reqs[1].FreshSession {
		t.Fatalf("expected fresh session reuse on 2nd run: %+v", disp.reqs)
	}

	// Pause, Resume, Delete lifecycle.
	paused := true
	edited, err := store.Update(context.Background(), created.ID, schedule.Patch{Paused: &paused}, now)
	if err != nil || !edited.Paused {
		t.Fatalf("pause failed: %+v err=%v", edited, err)
	}
	deleted, err := store.Delete(context.Background(), created.ID)
	if err != nil || !deleted {
		t.Fatalf("delete failed: deleted=%v err=%v", deleted, err)
	}
	if _, _, err := sched.RunNow(context.Background(), created.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
}
