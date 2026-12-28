package workflow

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

type RunStatus string

const (
	RunPending         RunStatus = "pending"
	RunRunning         RunStatus = "running"
	RunWaitingApproval RunStatus = "waiting_approval"
	RunPaused          RunStatus = "paused"
	RunCompleted       RunStatus = "completed"
	RunFailed          RunStatus = "failed"
	RunCancelled       RunStatus = "cancelled"
)

// Finished reports whether nothing can change the run any more.
func (s RunStatus) Finished() bool {
	return s == RunCompleted || s == RunFailed || s == RunCancelled
}

// ActionKind tells the caller what to do next with a run.
type ActionKind string

const (
	ActionExecute      ActionKind = "execute"
	ActionWaitApproval ActionKind = "wait_approval"
	ActionDone         ActionKind = "done"
	ActionStopped      ActionKind = "stopped"
)

// StepRun records one attempt of a step. StartedAt is when the run last
// changed before the attempt, which is when the step became current.
type StepRun struct {
	StepID    string    `json:"step_id"`
	Attempt   int       `json:"attempt"`
	Status    RunStatus `json:"status"`
	Output    any       `json:"output,omitempty"`
	Error     string    `json:"error,omitempty"`
	Answer    string    `json:"answer,omitempty"`
	StartedAt time.Time `json:"started_at,omitzero"`
	EndedAt   time.Time `json:"ended_at,omitzero"`
}

// Run is the saved progress of one workflow execution. State is shared by
// all steps and holds their outputs under each step's OutputKey.
type Run struct {
	ID          string         `json:"id"`
	WorkflowID  string         `json:"workflow_id"`
	Project     string         `json:"project"`
	Target      string         `json:"target,omitempty"`
	Tags        []string       `json:"tags,omitempty"`
	Status      RunStatus      `json:"status"`
	CurrentStep int            `json:"current_step"`
	StepRuns    []StepRun      `json:"step_runs,omitempty"`
	State       map[string]any `json:"state,omitempty"`
	LastError   string         `json:"last_error,omitempty"`
	CreatedAt   time.Time      `json:"created_at,omitzero"`
	UpdatedAt   time.Time      `json:"updated_at,omitzero"`
	CompletedAt time.Time      `json:"completed_at,omitzero"`
}

// StepResult is the outcome of an agent or code step. A non-empty Err
// means the attempt failed.
type StepResult struct {
	Output any    `json:"output,omitempty"`
	Err    string `json:"error,omitempty"`
}

// StartRun creates a run of def unless activeRuns already reaches the
// effective MaxConcurrency. The run copies initialState and starts pending,
// or waiting for approval when the first step is an approval step.
func StartRun(def Definition, runID, target string, initialState map[string]any, activeRuns int, now time.Time) (Run, error) {
	if err := def.Validate(); err != nil {
		return Run{}, err
	}
	if strings.TrimSpace(runID) == "" {
		return Run{}, fmt.Errorf("%w: run id is required", ErrInvalidRun)
	}
	if limit := max(def.MaxConcurrency, 1); activeRuns >= limit {
		return Run{}, fmt.Errorf("%w: %d of %d runs of %q are active", ErrConcurrencyLimit, activeRuns, limit, def.ID)
	}
	run := Run{
		ID:         runID,
		WorkflowID: def.ID,
		Project:    def.Project,
		Target:     target,
		Tags:       slices.Clone(def.Tags),
		State:      cloneState(initialState),
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	return land(def, run, RunPending, now), nil
}

// NextAction returns the step the caller should act on. Done and stopped
// runs return a zero Step and index -1.
func NextAction(def Definition, run Run) (step Step, idx int, action ActionKind) {
	switch run.Status {
	case RunPaused, RunFailed, RunCancelled:
		return Step{}, -1, ActionStopped
	case RunCompleted:
		return Step{}, -1, ActionDone
	}
	if run.CurrentStep >= len(def.Steps) {
		return Step{}, -1, ActionDone
	}
	step = def.Steps[run.CurrentStep]
	// The definition may have changed since the run began to wait.
	if step.Kind == StepApproval || run.Status == RunWaitingApproval {
		return step, run.CurrentStep, ActionWaitApproval
	}
	return step, run.CurrentStep, ActionExecute
}

// ApplyStepResult records an attempt of the current agent or code step.
// A failed attempt is retried while its number is at most step.Retries;
// after that the step's FailurePolicy pauses, fails, or skips past the
// step. A result for any other step index is rejected, so a duplicate
// delivery after a restart cannot advance the run twice. On error the run is
// returned unchanged.
func ApplyStepResult(def Definition, run Run, stepIdx int, res StepResult, now time.Time) (Run, error) {
	if run.Status != RunPending && run.Status != RunRunning {
		return run, fmt.Errorf("%w: run %q is %s", ErrInvalidTransition, run.ID, run.Status)
	}
	step, err := current(def, run)
	if err != nil {
		return run, err
	}
	if stepIdx != run.CurrentStep {
		return run, fmt.Errorf("%w: result for step %d but run %q is on step %d", ErrInvalidRun, stepIdx, run.ID, run.CurrentStep)
	}
	if step.Kind == StepApproval {
		return run, fmt.Errorf("%w: step %q waits for approval", ErrInvalidRun, step.ID)
	}
	n := Attempt(run, step.ID)
	sr := StepRun{StepID: step.ID, Attempt: n, Status: RunCompleted, Output: res.Output, Error: res.Err}
	if res.Err == "" {
		run = record(run, sr, now)
		if step.OutputKey != "" {
			run.State[step.OutputKey] = res.Output
		}
		return advance(def, run, now), nil
	}
	sr.Status = RunFailed
	run = record(run, sr, now)
	run.LastError = fmt.Sprintf("step %q attempt %d: %s", step.ID, n, res.Err)
	switch {
	case n <= step.Retries:
		run.Status = RunRunning
	case step.OnFailure == OnFailPause:
		run.Status = RunPaused
	case step.OnFailure == OnFailContinue:
		return advance(def, run, now), nil
	default:
		run.Status = RunFailed
	}
	return run, nil
}

// ResolveApproval answers the approval step a run is waiting on. An approved
// answer must be one of the step's Options when it has any, and is stored
// under its OutputKey. A rejection fails the run. On error the run is
// returned unchanged.
func ResolveApproval(def Definition, run Run, approved bool, answer string, now time.Time) (Run, error) {
	if run.Status != RunWaitingApproval {
		return run, fmt.Errorf("%w: run %q is %s, not %s", ErrInvalidTransition, run.ID, run.Status, RunWaitingApproval)
	}
	step, err := current(def, run)
	if err != nil {
		return run, err
	}
	if step.Kind != StepApproval {
		return run, fmt.Errorf("%w: step %q is not an approval step", ErrInvalidRun, step.ID)
	}
	if approved && len(step.Options) > 0 && !slices.Contains(step.Options, answer) {
		return run, fmt.Errorf("%w: answer %q is not one of %q", ErrInvalidRun, answer, step.Options)
	}
	sr := StepRun{StepID: step.ID, Attempt: Attempt(run, step.ID), Status: RunCompleted, Answer: answer}
	if !approved {
		sr.Status, sr.Error = RunFailed, "approval rejected"
		run = record(run, sr, now)
		run.Status = RunFailed
		run.LastError = fmt.Sprintf("step %q: approval rejected", step.ID)
		return run, nil
	}
	run = record(run, sr, now)
	if step.OutputKey != "" {
		run.State[step.OutputKey] = answer
	}
	return advance(def, run, now), nil
}

// PauseRun stops a pending or running run before its next step. A result
// that arrives while paused is rejected, so the step runs again on resume.
// A run waiting for approval is already waiting for a person and cannot be
// paused.
func PauseRun(run Run, now time.Time) (Run, error) {
	return transition(run, now, RunPaused, RunPending, RunRunning)
}

// ResumeRun continues a paused run from its current step.
func ResumeRun(run Run, now time.Time) (Run, error) {
	return transition(run, now, RunRunning, RunPaused)
}

// CancelRun ends a run that has not finished.
func CancelRun(run Run, now time.Time) (Run, error) {
	return transition(run, now, RunCancelled, RunPending, RunRunning, RunWaitingApproval, RunPaused)
}

// FailRun ends a running run whose step result could not be recorded. The step
// may have changed something, so it must not run again on its own.
func FailRun(run Run, reason string, now time.Time) (Run, error) {
	next, err := transition(run, now, RunFailed, RunRunning)
	if err == nil {
		next.LastError = reason
	}
	return next, err
}

// ResumableRuns returns the runs a restarted server should continue, oldest
// first, then by ID.
func ResumableRuns(runs []Run) []Run {
	var out []Run
	for _, r := range runs {
		if r.Status == RunPending || r.Status == RunRunning {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b Run) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), strings.Compare(a.ID, b.ID))
	})
	return out
}

func transition(run Run, now time.Time, to RunStatus, from ...RunStatus) (Run, error) {
	if !slices.Contains(from, run.Status) {
		return run, fmt.Errorf("%w: cannot move run %q from %s to %s", ErrInvalidTransition, run.ID, run.Status, to)
	}
	run.Status, run.UpdatedAt = to, now
	return run, nil
}

func current(def Definition, run Run) (Step, error) {
	if run.WorkflowID != def.ID {
		return Step{}, fmt.Errorf("%w: run %q belongs to workflow %q, not %q", ErrInvalidRun, run.ID, run.WorkflowID, def.ID)
	}
	if run.CurrentStep < 0 || run.CurrentStep >= len(def.Steps) {
		return Step{}, fmt.Errorf("%w: run %q has no step %d", ErrInvalidRun, run.ID, run.CurrentStep)
	}
	return def.Steps[run.CurrentStep], nil
}

// Attempt numbers the attempts of a step from 1. Steps never repeat, so every
// earlier record of the step is an earlier attempt. The number stays the same
// until a result is recorded.
func Attempt(run Run, stepID string) int {
	n := 1
	for _, sr := range run.StepRuns {
		if sr.StepID == stepID {
			n++
		}
	}
	return n
}

// record appends sr without writing to the caller's StepRuns or State.
func record(run Run, sr StepRun, now time.Time) Run {
	sr.StartedAt, sr.EndedAt = run.UpdatedAt, now
	run.StepRuns = append(slices.Clip(run.StepRuns), sr)
	run.State = cloneState(run.State)
	run.UpdatedAt = now
	return run
}

func advance(def Definition, run Run, now time.Time) Run {
	run.CurrentStep++
	return land(def, run, RunRunning, now)
}

// land sets the status for the step the run now points at, so a run on an
// approval step is always waiting for it.
func land(def Definition, run Run, active RunStatus, now time.Time) Run {
	switch {
	case run.CurrentStep >= len(def.Steps):
		run.Status, run.CompletedAt = RunCompleted, now
	case def.Steps[run.CurrentStep].Kind == StepApproval:
		run.Status = RunWaitingApproval
	default:
		run.Status = active
	}
	return run
}

func cloneState(state map[string]any) map[string]any {
	out := make(map[string]any, len(state)+1)
	maps.Copy(out, state)
	return out
}
