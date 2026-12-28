package automation

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/infra/private"
	"github.com/Koki-Taniguchi/hive/internal/schedule"
)

const (
	schedulesFile = "schedules.json"
	saveTimeout   = 5 * time.Second
)

var ErrNotFound = errors.New("not found")

type scheduleDocument struct {
	Version int             `json:"version"`
	Tasks   []schedule.Task `json:"tasks"`
}

// ScheduleStore persists scheduled tasks in <HIVE_HOME>/userdata/schedules.json
// with atomic replacement and cross-process flock serialization.
type ScheduleStore struct {
	store private.Store
}

func NewScheduleStore(home string) ScheduleStore {
	return ScheduleStore{store: private.Store{Dir: filepath.Join(home, "userdata")}}
}

func (s ScheduleStore) readDoc() (scheduleDocument, error) {
	var doc scheduleDocument
	err := s.store.Read(schedulesFile, &doc)
	if errors.Is(err, fs.ErrNotExist) {
		return scheduleDocument{Version: 1}, nil
	}
	if err != nil {
		return scheduleDocument{}, err
	}
	return doc, nil
}

func (s ScheduleStore) List() ([]schedule.Task, error) {
	doc, err := s.readDoc()
	if err != nil {
		return nil, err
	}
	out := slices.Clone(doc.Tasks)
	slices.SortFunc(out, func(a, b schedule.Task) int {
		if c := a.Created.Compare(b.Created); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out, nil
}

func (s ScheduleStore) Get(id string) (schedule.Task, bool, error) {
	doc, err := s.readDoc()
	if err != nil {
		return schedule.Task{}, false, err
	}
	for _, t := range doc.Tasks {
		if t.ID == id {
			return t, true, nil
		}
	}
	return schedule.Task{}, false, nil
}

func (s ScheduleStore) Create(ctx context.Context, task schedule.Task, now time.Time) (schedule.Task, error) {
	if strings.TrimSpace(task.ID) == "" {
		task.ID = newID("sch")
	}
	task = task.Normalize()
	if err := task.Validate(); err != nil {
		return schedule.Task{}, err
	}
	if task.Created.IsZero() {
		task.Created = now
	}
	task.Updated = now
	if task.NextRun.IsZero() {
		next, ok, err := schedule.ComputeNextRun(task, now)
		if err != nil {
			return schedule.Task{}, err
		}
		if ok {
			task.NextRun = next
		}
	}
	err := s.store.Locked(ctx, schedulesFile, func(d private.Document) error {
		var doc scheduleDocument
		if err := d.Read(&doc); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		doc.Version = 1
		for _, existing := range doc.Tasks {
			if existing.ID == task.ID {
				return fmt.Errorf("schedule %q already exists", task.ID)
			}
		}
		doc.Tasks = append(doc.Tasks, task)
		return d.Write(doc)
	})
	if err != nil {
		return schedule.Task{}, err
	}
	return task, nil
}

func (s ScheduleStore) Update(ctx context.Context, id string, patch schedule.Patch, now time.Time) (schedule.Task, error) {
	var updated schedule.Task
	err := s.store.Locked(ctx, schedulesFile, func(d private.Document) error {
		var doc scheduleDocument
		if err := d.Read(&doc); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return ErrNotFound
			}
			return err
		}
		for i, t := range doc.Tasks {
			if t.ID == id {
				next, err := schedule.ApplyPatch(t, patch, now)
				if err != nil {
					return err
				}
				doc.Tasks[i] = next
				updated = next
				return d.Write(doc)
			}
		}
		return ErrNotFound
	})
	return updated, err
}

func (s ScheduleStore) Delete(ctx context.Context, id string) (bool, error) {
	deleted := false
	err := s.store.Locked(ctx, schedulesFile, func(d private.Document) error {
		var doc scheduleDocument
		if err := d.Read(&doc); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		for i, t := range doc.Tasks {
			if t.ID == id {
				doc.Tasks = slices.Delete(doc.Tasks, i, i+1)
				deleted = true
				return d.Write(doc)
			}
		}
		return nil
	})
	return deleted, err
}

func (s ScheduleStore) RecordOutcome(ctx context.Context, id string, out schedule.RunOutcome, now time.Time) (schedule.Task, error) {
	var updated schedule.Task
	err := s.store.Locked(ctx, schedulesFile, func(d private.Document) error {
		var doc scheduleDocument
		if err := d.Read(&doc); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return ErrNotFound
			}
			return err
		}
		for i, t := range doc.Tasks {
			if t.ID == id {
				next, err := schedule.ApplyOutcome(t, out, now)
				if err != nil {
					return err
				}
				doc.Tasks[i] = next
				updated = next
				return d.Write(doc)
			}
		}
		return ErrNotFound
	})
	return updated, err
}

// Scheduler runs due scheduled tasks on a background tick inside `hive serve`.
type Scheduler struct {
	Store    ScheduleStore
	Dispatch Dispatcher
	Now      func() time.Time
	Interval time.Duration
	OnNotify func(task schedule.Task, res DispatchResult, err error)

	mu     sync.Mutex
	active map[string]bool
}

func (s *Scheduler) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now() // cron fields mean local time
}

func (s *Scheduler) claim(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active == nil {
		s.active = make(map[string]bool)
	}
	if s.active[id] {
		return false
	}
	s.active[id] = true
	return true
}

func (s *Scheduler) release(id string) {
	s.mu.Lock()
	delete(s.active, id)
	s.mu.Unlock()
}

// Tick finds all due tasks and executes them.
func (s *Scheduler) Tick(ctx context.Context) (int, error) {
	tasks, err := s.Store.List()
	if err != nil {
		return 0, err
	}
	now := s.now()
	due := schedule.DueTasks(tasks, now)
	ran := 0
	for _, task := range due {
		if ctx.Err() != nil {
			return ran, ctx.Err()
		}
		if !s.claim(task.ID) {
			continue
		}
		func(id string) {
			defer s.release(id)
			// The user may have changed it during the runs before it.
			t, ok, err := s.Store.Get(id)
			if err != nil || !ok || !schedule.IsDue(t, now) {
				return
			}
			ran++
			_, _, _ = s.execute(ctx, t, t.NextRun)
		}(task.ID)
	}
	return ran, nil
}

// RunNow immediately triggers a scheduled task by ID regardless of NextRun or Paused.
func (s *Scheduler) RunNow(ctx context.Context, id string) (schedule.Task, DispatchResult, error) {
	task, ok, err := s.Store.Get(id)
	if err != nil {
		return schedule.Task{}, DispatchResult{}, err
	}
	if !ok {
		return schedule.Task{}, DispatchResult{}, ErrNotFound
	}
	if !s.claim(task.ID) {
		return schedule.Task{}, DispatchResult{}, fmt.Errorf("schedule %q is already running", id)
	}
	defer s.release(task.ID)
	return s.execute(ctx, task, time.Time{})
}

// execute runs the planned slot of a task, or an extra run if slot is zero.
func (s *Scheduler) execute(ctx context.Context, task schedule.Task, slot time.Time) (schedule.Task, DispatchResult, error) {
	runKey := newID("sch_" + task.ID)
	if !slot.IsZero() {
		// The journal has one receipt for each key. If hive stops before it
		// saves the outcome, the next try finds the first run and starts none.
		runKey = fmt.Sprintf("sch_%s_%d", task.ID, slot.UnixNano())
	}
	plan := schedule.PlanRun(task, runKey)
	res, dispatchErr := s.Dispatch.Dispatch(ctx, DispatchRequest{
		ThreadID:     plan.ThreadID,
		FreshSession: plan.FreshSession,
		SteerIfBusy:  plan.SteerIfBusy,
		Project:      plan.Project,
		Prompt:       plan.Prompt,
		Provider:     plan.Provider,
		Model:        plan.Model,
		Effort:       plan.Effort,
		Mode:         plan.Mode,
		Key:          plan.RunKey,
	})
	if dispatchErr != nil && ctx.Err() != nil {
		// The task may not have started. Keep the slot for the next start.
		return task, res, dispatchErr
	}
	outcome := schedule.RunOutcome{
		ThreadID: res.ThreadID,
		Reply:    res.Reply,
		Err:      res.Failure,
		Sent:     res.Enqueued || res.Steered,
		Slot:     slot,
		Planned:  task.NextRun,
	}
	if dispatchErr != nil {
		outcome.Err = dispatchErr.Error()
	}
	// A run that was dispatched counts even if the server stops now.
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
	defer cancel()
	updated, recErr := s.Store.RecordOutcome(saveCtx, task.ID, outcome, s.now())
	if recErr != nil {
		return task, res, errors.Join(dispatchErr, recErr)
	}
	if s.OnNotify != nil && schedule.ShouldNotify(updated, updated.LastStatus) {
		s.OnNotify(updated, res, dispatchErr)
	}
	return updated, res, dispatchErr
}

// Start runs the scheduler loop until ctx is cancelled.
func (s *Scheduler) Start(ctx context.Context) {
	interval := s.Interval
	if interval <= 0 {
		interval = 15 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	_, _ = s.Tick(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_, _ = s.Tick(ctx)
		}
	}
}
