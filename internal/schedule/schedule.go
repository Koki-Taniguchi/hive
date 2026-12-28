package schedule

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

type Kind string

const (
	KindCron     Kind = "cron"
	KindInterval Kind = "interval"
	KindOnce     Kind = "once"
)

type TargetKind string

const (
	TargetNewThread    TargetKind = "new_thread"
	TargetReuseThread  TargetKind = "reuse_thread"
	TargetFreshSession TargetKind = "fresh_session"
)

type DeliveryMode string

const (
	DeliveryQueue        DeliveryMode = "queue"
	DeliverySteerOrStart DeliveryMode = "steer_or_start"
)

const (
	StatusOK            = "ok"
	StatusSilentSettled = "silent_settled"
	StatusFailed        = "failed"
	StatusSent          = "sent" // to an existing conversation, which shows the result
	StatusRunning       = "running"
)

const MinIntervalSeconds int64 = 10

var (
	ErrInvalidTask = errors.New("invalid scheduled task")
)

// Task defines a periodic or one-shot scheduled agent task (CFG-09).
type Task struct {
	ID              string       `json:"id"`
	Name            string       `json:"name"`
	Project         string       `json:"project"`
	Prompt          string       `json:"prompt"`
	Provider        string       `json:"provider,omitempty"`
	Model           string       `json:"model,omitempty"`
	Effort          string       `json:"effort,omitempty"`
	Mode            string       `json:"mode,omitempty"`
	Kind            Kind         `json:"kind"`
	Cron            string       `json:"cron,omitempty"`
	IntervalSeconds int64        `json:"interval_seconds,omitempty"`
	RunAt           time.Time    `json:"run_at,omitzero"`
	Target          TargetKind   `json:"target"`
	ThreadID        string       `json:"thread_id,omitempty"`
	Delivery        DeliveryMode `json:"delivery"`
	SilentSettle    bool         `json:"silent_settle"`
	Paused          bool         `json:"paused,omitempty"`
	NextRun         time.Time    `json:"next_run,omitzero"`
	LastRun         time.Time    `json:"last_run,omitzero"`
	LastThread      string       `json:"last_thread,omitempty"`
	LastStatus      string       `json:"last_status,omitempty"`
	LastError       string       `json:"last_error,omitempty"`
	RunCount        int          `json:"run_count,omitempty"`
	Created         time.Time    `json:"created,omitzero"`
	Updated         time.Time    `json:"updated,omitzero"`
}

// Normalize fills default Target and Delivery fields without mutating the caller's value.
func (t Task) Normalize() Task {
	t.ID = strings.TrimSpace(t.ID)
	t.Name = strings.TrimSpace(t.Name)
	t.Project = strings.TrimSpace(t.Project)
	t.Prompt = strings.TrimSpace(t.Prompt)
	t.Cron = strings.TrimSpace(t.Cron)
	if t.Target == "" {
		t.Target = TargetNewThread
	}
	if t.Delivery == "" {
		t.Delivery = DeliveryQueue
	}
	return t
}

// Validate checks task configuration invariants.
func (t Task) Validate() error {
	t = t.Normalize()
	if t.ID == "" {
		return fmt.Errorf("%w: id is required", ErrInvalidTask)
	}
	if t.Name == "" {
		return fmt.Errorf("%w: name is required", ErrInvalidTask)
	}
	if t.Project == "" {
		return fmt.Errorf("%w: project is required", ErrInvalidTask)
	}
	if t.Prompt == "" {
		return fmt.Errorf("%w: prompt is required", ErrInvalidTask)
	}
	switch t.Target {
	case TargetNewThread, TargetReuseThread, TargetFreshSession:
	default:
		return fmt.Errorf("%w: unsupported target %q", ErrInvalidTask, t.Target)
	}
	switch t.Delivery {
	case DeliveryQueue, DeliverySteerOrStart:
	default:
		return fmt.Errorf("%w: unsupported delivery %q", ErrInvalidTask, t.Delivery)
	}
	switch t.Kind {
	case KindCron:
		expr, err := ParseCron(t.Cron)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrInvalidTask, err)
		}
		if _, ok := expr.Next(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)); !ok {
			return fmt.Errorf("%w: cron schedule never matches", ErrInvalidTask)
		}
	case KindInterval:
		if t.IntervalSeconds < MinIntervalSeconds {
			return fmt.Errorf("%w: interval must be at least %ds", ErrInvalidTask, MinIntervalSeconds)
		}
	case KindOnce:
		if t.RunAt.IsZero() {
			return fmt.Errorf("%w: run_at is required for one-shot tasks", ErrInvalidTask)
		}
	default:
		return fmt.Errorf("%w: unsupported kind %q", ErrInvalidTask, t.Kind)
	}
	return nil
}

// ComputeNextRun returns the next scheduled run time relative to `now`.
// For a completed one-shot task (RunCount > 0), ok is false.
func ComputeNextRun(t Task, now time.Time) (time.Time, bool, error) {
	t = t.Normalize()
	if err := t.Validate(); err != nil {
		return time.Time{}, false, err
	}
	switch t.Kind {
	case KindOnce:
		if t.RunCount > 0 {
			return time.Time{}, false, nil
		}
		return t.RunAt, true, nil
	case KindInterval:
		return now.Add(time.Duration(t.IntervalSeconds) * time.Second), true, nil
	case KindCron:
		expr, err := ParseCron(t.Cron)
		if err != nil {
			return time.Time{}, false, err
		}
		next, ok := expr.Next(now)
		return next, ok, nil
	default:
		return time.Time{}, false, fmt.Errorf("%w: unsupported kind %q", ErrInvalidTask, t.Kind)
	}
}

// IsDue reports whether a task should execute at `now`.
func IsDue(t Task, now time.Time) bool {
	if t.Paused || t.NextRun.IsZero() {
		return false
	}
	return !t.NextRun.After(now)
}

// DueTasks returns all due tasks ordered deterministically by NextRun ascending, then ID.
func DueTasks(tasks []Task, now time.Time) []Task {
	var due []Task
	for _, t := range tasks {
		if IsDue(t, now) {
			due = append(due, t)
		}
	}
	slices.SortFunc(due, func(a, b Task) int {
		if c := a.NextRun.Compare(b.NextRun); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return due
}

// RunPlan describes how the daemon executes a single scheduled task fire.
type RunPlan struct {
	TaskID       string
	RunKey       string
	ThreadID     string // empty means start a new thread
	FreshSession bool   // true for TargetFreshSession: clear/reset session before sending
	Delivery     DeliveryMode
	SteerIfBusy  bool
	Prompt       string
	Project      string
	Provider     string
	Model        string
	Effort       string
	Mode         string
	SilentSettle bool
}

// PlanRun translates a Task into a concrete execution plan.
func PlanRun(t Task, runKey string) RunPlan {
	t = t.Normalize()
	threadID := ""
	if t.Target == TargetReuseThread || t.Target == TargetFreshSession {
		threadID = t.ThreadID
	}
	return RunPlan{
		TaskID:       t.ID,
		RunKey:       runKey,
		ThreadID:     threadID,
		FreshSession: t.Target == TargetFreshSession,
		Delivery:     t.Delivery,
		SteerIfBusy:  t.Delivery == DeliverySteerOrStart,
		Prompt:       t.Prompt,
		Project:      t.Project,
		Provider:     t.Provider,
		Model:        t.Model,
		Effort:       t.Effort,
		Mode:         t.Mode,
		SilentSettle: t.SilentSettle,
	}
}

// RunOutcome summarizes the result of executing a RunPlan.
type RunOutcome struct {
	ThreadID string
	Reply    string
	Err      string
	Sent     bool      // the prompt waits in a conversation or joined its turn
	Slot     time.Time // the planned time, or zero for a run on request
	Planned  time.Time // NextRun when the run began
}

// ApplyOutcome updates a Task after an execution completes and advances NextRun.
// Per CFG-09, a reply-less success with SilentSettle marks status "silent_settled".
// If the user has moved the task during the run, the new time stays.
func ApplyOutcome(t Task, out RunOutcome, now time.Time) (Task, error) {
	t = t.Normalize()
	moved := !t.NextRun.Equal(out.Planned)
	t.LastRun = now
	t.Updated = now
	if !moved || t.Kind != KindOnce { // else its run is still to come
		t.RunCount++
	}
	if out.ThreadID != "" {
		t.LastThread = out.ThreadID
		if (t.Target == TargetReuseThread || t.Target == TargetFreshSession) && t.ThreadID == "" {
			t.ThreadID = out.ThreadID
		}
	}
	switch {
	case strings.TrimSpace(out.Err) != "":
		t.LastStatus = StatusFailed
		t.LastError = strings.TrimSpace(out.Err)
	case out.Sent:
		t.LastStatus = StatusSent
		t.LastError = ""
	case strings.TrimSpace(out.Reply) == "" && t.SilentSettle:
		t.LastStatus = StatusSilentSettled
		t.LastError = ""
	default:
		t.LastStatus = StatusOK
		t.LastError = ""
	}
	if moved {
		return t, nil
	}
	if t.Kind == KindOnce {
		t.NextRun = time.Time{}
		t.Paused = true
		return t, nil
	}
	// The clock may have stepped back since the slot ran. Do not plan it again.
	from := now
	if out.Slot.After(now) {
		from = out.Slot.In(now.Location())
	}
	next, ok, err := ComputeNextRun(t, from)
	if err != nil {
		return t, err
	}
	if ok {
		t.NextRun = next
	} else {
		t.NextRun = time.Time{}
	}
	return t, nil
}

// ShouldNotify reports whether a run outcome should alert the user.
// Silent-settled runs settle quietly without notification (CFG-09).
func ShouldNotify(t Task, status string) bool {
	if status == StatusSilentSettled && t.SilentSettle {
		return false
	}
	return true
}

// Patch holds optional fields for editing an existing scheduled task.
type Patch struct {
	Name            *string
	Prompt          *string
	Provider        *string
	Model           *string
	Effort          *string
	Mode            *string
	Kind            *Kind
	Cron            *string
	IntervalSeconds *int64
	RunAt           *time.Time
	Target          *TargetKind
	ThreadID        *string
	Delivery        *DeliveryMode
	SilentSettle    *bool
	Paused          *bool
}

// ApplyPatch applies an edit patch, validates the resulting task, and recomputes NextRun
// whenever schedule timing or pause state changes.
func ApplyPatch(t Task, p Patch, now time.Time) (Task, error) {
	timingChanged := false
	resumed := false
	if p.Name != nil {
		t.Name = *p.Name
	}
	if p.Prompt != nil {
		t.Prompt = *p.Prompt
	}
	if p.Provider != nil {
		t.Provider = *p.Provider
	}
	if p.Model != nil {
		t.Model = *p.Model
	}
	if p.Effort != nil {
		t.Effort = *p.Effort
	}
	if p.Mode != nil {
		t.Mode = *p.Mode
	}
	if p.Kind != nil {
		t.Kind = *p.Kind
		timingChanged = true
	}
	if p.Cron != nil {
		t.Cron = *p.Cron
		timingChanged = true
	}
	if p.IntervalSeconds != nil {
		t.IntervalSeconds = *p.IntervalSeconds
		timingChanged = true
	}
	if p.RunAt != nil {
		t.RunAt = *p.RunAt
		if t.Kind == KindOnce {
			t.RunCount = 0
		}
		timingChanged = true
	}
	if p.Target != nil {
		t.Target = *p.Target
	}
	if p.ThreadID != nil {
		t.ThreadID = *p.ThreadID
	}
	if p.Delivery != nil {
		t.Delivery = *p.Delivery
	}
	if p.SilentSettle != nil {
		t.SilentSettle = *p.SilentSettle
	}
	if p.Paused != nil {
		if t.Paused && !*p.Paused {
			resumed = true
		}
		t.Paused = *p.Paused
	}
	t = t.Normalize()
	if err := t.Validate(); err != nil {
		return Task{}, err
	}
	if timingChanged || (resumed && (t.NextRun.IsZero() || t.NextRun.Before(now))) {
		next, ok, err := ComputeNextRun(t, now)
		if err != nil {
			return Task{}, err
		}
		if ok {
			t.NextRun = next
		} else {
			t.NextRun = time.Time{}
		}
	}
	t.Updated = now
	return t, nil
}
