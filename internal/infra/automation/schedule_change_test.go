package automation

import (
	"context"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/schedule"
)

func TestOneTimeTaskMovedDuringItsRunRunsAgain(t *testing.T) {
	store := NewScheduleStore(t.TempDir())
	task := createTask(t, store, schedule.Task{Kind: schedule.KindOnce, RunAt: slot})
	now, later := slot, slot.Add(time.Hour)
	runs := 0
	s := &Scheduler{Store: store, Now: func() time.Time { return now }, Dispatch: dispatchFunc(
		func(ctx context.Context, _ DispatchRequest) (DispatchResult, error) {
			if runs++; runs == 1 {
				if _, err := store.Update(ctx, task.ID, schedule.Patch{RunAt: &later}, now); err != nil {
					t.Error(err)
				}
			}
			return DispatchResult{ThreadID: "thr"}, nil
		})}
	tick(t, s, t.Context())
	if got, _, err := store.Get(task.ID); err != nil || !got.NextRun.Equal(later) || got.Paused {
		t.Fatalf("the new time is lost: %+v %v", got, err)
	}
	for range 2 {
		now = later
		tick(t, s, t.Context())
	}
	if got, _, err := store.Get(task.ID); err != nil || runs != 2 || !got.NextRun.IsZero() {
		t.Fatalf("%d runs: %+v %v", runs, got, err)
	}
}

// The tasks of a tick run one after the other. The user can change one while
// it waits for the others.
func TestDueTaskChangedBeforeItsTurn(t *testing.T) {
	yes, later := true, slot.Add(time.Hour)
	for name, change := range map[string]func(ScheduleStore, string) error{
		"pause": func(s ScheduleStore, id string) error {
			_, err := s.Update(t.Context(), id, schedule.Patch{Paused: &yes}, slot)
			return err
		},
		"move": func(s ScheduleStore, id string) error {
			_, err := s.Update(t.Context(), id, schedule.Patch{RunAt: &later}, slot)
			return err
		},
		"delete": func(s ScheduleStore, id string) error {
			_, err := s.Delete(t.Context(), id)
			return err
		},
	} {
		store := NewScheduleStore(t.TempDir())
		createTask(t, store, schedule.Task{Kind: schedule.KindOnce, RunAt: slot.Add(-time.Minute)})
		second := createTask(t, store, schedule.Task{Kind: schedule.KindOnce, RunAt: slot})
		runs := 0
		s := &Scheduler{Store: store, Now: func() time.Time { return slot }, Dispatch: dispatchFunc(
			func(context.Context, DispatchRequest) (DispatchResult, error) {
				if runs++; runs == 1 {
					if err := change(store, second.ID); err != nil {
						t.Error(err)
					}
				}
				return DispatchResult{ThreadID: "thr"}, nil
			})}
		if ran, err := s.Tick(t.Context()); err != nil || ran != 1 || runs != 1 {
			t.Errorf("%s: %d tasks and %d runs, %v", name, ran, runs, err)
		}
	}
}

func TestFailedTurnIsAFailedRun(t *testing.T) {
	store := NewScheduleStore(t.TempDir())
	task := createTask(t, store, schedule.Task{Kind: schedule.KindOnce, RunAt: slot, SilentSettle: true})
	s := &Scheduler{Store: store, Now: func() time.Time { return slot }, Dispatch: dispatchFunc(
		func(context.Context, DispatchRequest) (DispatchResult, error) {
			return DispatchResult{ThreadID: "thr", Failure: "the provider refused"}, nil
		})}
	tick(t, s, t.Context())
	if got, _, err := store.Get(task.ID); err != nil || got.LastStatus != schedule.StatusFailed || got.LastError != "the provider refused" || got.LastThread != "thr" {
		t.Fatalf("%+v %v", got, err)
	}
}

// The answer comes later and only in the conversation.
func TestPromptForAnExistingConversationIsNotAResult(t *testing.T) {
	for _, res := range []DispatchResult{{ThreadID: "thr", Enqueued: true}, {ThreadID: "thr", Steered: true}} {
		store := NewScheduleStore(t.TempDir())
		task := createTask(t, store, schedule.Task{Kind: schedule.KindOnce, RunAt: slot, SilentSettle: true})
		s := &Scheduler{Store: store, Now: func() time.Time { return slot }, Dispatch: dispatchFunc(
			func(context.Context, DispatchRequest) (DispatchResult, error) { return res, nil })}
		tick(t, s, t.Context())
		if got, _, err := store.Get(task.ID); err != nil || got.LastStatus != schedule.StatusSent {
			t.Errorf("%+v: %+v %v", res, got, err)
		}
	}
}
