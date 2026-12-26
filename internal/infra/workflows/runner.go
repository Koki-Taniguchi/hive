package workflows

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/infra/automation"
	"github.com/Koki-Taniguchi/hive/internal/shell"
	"github.com/Koki-Taniguchi/hive/internal/workflow"
)

const (
	maxStepOutput = 256 << 10 // each of stdout and stderr
	saveTimeout   = 10 * time.Second
)

// errChanged means that somebody else changed the run in the meantime.
var errChanged = errors.New("workflow run changed")

// CodeRunner executes one external code step exchanging JSON over stdin/stdout (J-02 (b)).
type CodeRunner func(ctx context.Context, project string, command string, args []string, stdinJSON []byte) ([]byte, error)

// Runner drives durable workflow runs, persisting state after every step so a
// restarted server resumes from the last completed stage (CFG-15).
type Runner struct {
	Store    Store
	Dispatch automation.Dispatcher
	ExecCode CodeRunner
	Now      func() time.Time
}

func (r Runner) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now().UTC()
}

// limitedBuffer stops the copy, and with it the command, at the limit. It does
// not embed the buffer, whose ReadFrom would bypass Write.
type limitedBuffer struct {
	buf      bytes.Buffer
	exceeded bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if len(p) > maxStepOutput-b.buf.Len() {
		b.exceeded = true
		return 0, errors.New("output limit exceeded")
	}
	return b.buf.Write(p)
}

func (r Runner) runCode(ctx context.Context, project, command string, args []string, stdinJSON []byte) ([]byte, error) {
	if r.ExecCode != nil {
		return r.ExecCode(ctx, project, command, args, stdinJSON)
	}
	cmd := exec.CommandContext(ctx, command, args...)
	if project != "" {
		cmd.Dir = project
	}
	cmd.Stdin = bytes.NewReader(stdinJSON)
	var stdout, stderr limitedBuffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if stdout.exceeded || stderr.exceeded {
		return nil, fmt.Errorf("%s: output exceeds %d KiB", command, maxStepOutput>>10)
	}
	if err != nil {
		msg := strings.TrimSpace(stderr.buf.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("%s: %s", command, msg)
	}
	return stdout.buf.Bytes(), nil
}

// Start creates a new run for workflowID and advances it until completion,
// approval wait, pause, or failure.
func (r Runner) Start(ctx context.Context, workflowID, target string, initialState map[string]any) (workflow.Run, error) {
	def, ok, err := r.Store.GetDefinition(workflowID)
	if err != nil {
		return workflow.Run{}, err
	}
	if !ok {
		return workflow.Run{}, ErrNotFound
	}
	active, err := r.Store.ActiveRunCount(workflowID)
	if err != nil {
		return workflow.Run{}, err
	}
	run, err := workflow.StartRun(def, randomID("wfr"), target, initialState, active, r.now())
	if err != nil {
		return workflow.Run{}, err
	}
	if err := r.Store.SaveRun(ctx, run); err != nil {
		return workflow.Run{}, err
	}
	return r.Advance(ctx, run.ID)
}

// Advance executes ready steps of runID, saving after each step transition.
func (r Runner) Advance(ctx context.Context, runID string) (workflow.Run, error) {
	run, ok, err := r.Store.GetRun(runID)
	if err != nil {
		return workflow.Run{}, err
	}
	if !ok {
		return workflow.Run{}, ErrNotFound
	}
	def, ok, err := r.Store.GetDefinition(run.WorkflowID)
	if err != nil {
		return run, err
	}
	if !ok {
		return run, ErrNotFound
	}

	for {
		if ctx.Err() != nil {
			return run, ctx.Err()
		}
		step, idx, action := workflow.NextAction(def, run)
		if action != workflow.ActionExecute {
			return run, nil
		}
		if run.Status == workflow.RunPending {
			run, err = r.Store.UpdateRun(ctx, runID, func(stored workflow.Run) (workflow.Run, error) {
				if stored.Status != workflow.RunPending {
					return stored, errChanged
				}
				stored.Status, stored.UpdatedAt = workflow.RunRunning, r.now()
				return stored, nil
			})
			if errors.Is(err, errChanged) {
				return run, nil
			}
			if err != nil {
				return run, err
			}
		}
		res := r.executeStep(ctx, run, step)
		if ctx.Err() != nil && res.Err != "" {
			// The step was interrupted, so a restarted server repeats it.
			return run, ctx.Err()
		}
		run, err = r.finishStep(ctx, def, run, idx, res)
		if errors.Is(err, errChanged) {
			return run, nil
		}
		if err != nil {
			return run, err
		}
	}
}

// finishStep records the result of a step, unless the run was cancelled, paused
// or taken over by another runner while the step was running.
func (r Runner) finishStep(ctx context.Context, def workflow.Definition, run workflow.Run, idx int, res workflow.StepResult) (workflow.Run, error) {
	save := func(edit func(workflow.Run) (workflow.Run, error)) (workflow.Run, error) {
		// The step is done. Record that even when the server is stopping.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
		defer cancel()
		return r.Store.UpdateRun(ctx, run.ID, func(stored workflow.Run) (workflow.Run, error) {
			if stored.Status != run.Status || !stored.UpdatedAt.Equal(run.UpdatedAt) {
				return stored, errChanged
			}
			return edit(stored)
		})
	}
	next, err := save(func(stored workflow.Run) (workflow.Run, error) {
		return workflow.ApplyStepResult(def, stored, idx, res, r.now())
	})
	if err == nil || errors.Is(err, errChanged) {
		return next, err
	}
	reason := fmt.Sprintf("step %q ran, but its result could not be saved: %v", def.Steps[idx].ID, err)
	failed, failErr := save(func(stored workflow.Run) (workflow.Run, error) {
		return workflow.FailRun(stored, reason, r.now())
	})
	if failErr != nil && !errors.Is(failErr, errChanged) {
		return run, errors.Join(err, failErr)
	}
	return failed, failErr
}

func (r Runner) executeStep(ctx context.Context, run workflow.Run, step workflow.Step) workflow.StepResult {
	switch step.Kind {
	case workflow.StepAgent:
		if r.Dispatch == nil {
			return workflow.StepResult{Err: "agent dispatcher unavailable"}
		}
		prompt := workflow.RenderTemplate(step.Prompt, run.State)
		out, err := r.Dispatch.Dispatch(ctx, automation.DispatchRequest{
			Project:  run.Project,
			Prompt:   prompt,
			Provider: step.Provider,
			Model:    step.Model,
			Effort:   step.Effort,
			Mode:     step.Mode,
			Key:      fmt.Sprintf("%s_%s_%d", run.ID, step.ID, r.now().UnixNano()),
		})
		if err != nil {
			return failedStep(err)
		}
		return workflow.StepResult{
			Output: map[string]any{
				"reply":     out.Reply,
				"thread_id": out.ThreadID,
			},
		}

	case workflow.StepCode:
		renderedArgs := make([]string, len(step.Args))
		for i, a := range step.Args {
			renderedArgs[i] = workflow.RenderTemplate(a, run.State)
		}
		inputJSON, _ := json.Marshal(map[string]any{
			"run_id":  run.ID,
			"step_id": step.ID,
			"project": run.Project,
			"target":  run.Target,
			"state":   run.State,
		})
		stdout, err := r.runCode(ctx, run.Project, step.Command, renderedArgs, inputJSON)
		if err != nil {
			return failedStep(err)
		}
		trimmed := bytes.TrimSpace(stdout)
		if len(trimmed) == 0 {
			return workflow.StepResult{Output: ""}
		}
		var decoded any
		if json.Unmarshal(trimmed, &decoded) == nil {
			return workflow.StepResult{Output: decoded}
		}
		return workflow.StepResult{Output: string(trimmed)}

	default:
		return workflow.StepResult{Err: fmt.Sprintf("unsupported executable step kind %q", step.Kind)}
	}
}

// failedStep removes credentials from an error, which is stored and shown. It
// cleans first, since a color code can separate a label from its value.
func failedStep(err error) workflow.StepResult {
	msg, _ := shell.RedactSecrets(shell.CleanText(err.Error()))
	return workflow.StepResult{Err: msg}
}

// Approve resolves a RunWaitingApproval run and continues executing remaining steps if approved.
func (r Runner) Approve(ctx context.Context, runID string, approved bool, answer string) (workflow.Run, error) {
	run, ok, err := r.Store.GetRun(runID)
	if err != nil {
		return workflow.Run{}, err
	}
	if !ok {
		return workflow.Run{}, ErrNotFound
	}
	def, ok, err := r.Store.GetDefinition(run.WorkflowID)
	if err != nil {
		return run, err
	}
	if !ok {
		return run, ErrNotFound
	}
	run, err = r.Store.UpdateRun(ctx, runID, func(stored workflow.Run) (workflow.Run, error) {
		return workflow.ResolveApproval(def, stored, approved, answer, r.now())
	})
	if err != nil || !approved {
		return run, err
	}
	return r.Advance(ctx, runID)
}

func (r Runner) Pause(ctx context.Context, runID string) (workflow.Run, error) {
	return r.Store.UpdateRun(ctx, runID, func(stored workflow.Run) (workflow.Run, error) {
		return workflow.PauseRun(stored, r.now())
	})
}

func (r Runner) Resume(ctx context.Context, runID string) (workflow.Run, error) {
	run, err := r.Store.UpdateRun(ctx, runID, func(stored workflow.Run) (workflow.Run, error) {
		return workflow.ResumeRun(stored, r.now())
	})
	if err != nil {
		return run, err
	}
	return r.Advance(ctx, runID)
}

func (r Runner) Cancel(ctx context.Context, runID string) (workflow.Run, error) {
	return r.Store.UpdateRun(ctx, runID, func(stored workflow.Run) (workflow.Run, error) {
		return workflow.CancelRun(stored, r.now())
	})
}

// RecoverInterrupted resumes runs left in pending/running state after a server restart (CFG-15).
func (r Runner) RecoverInterrupted(ctx context.Context) (int, error) {
	runs, err := r.Store.ListRuns("")
	if err != nil {
		return 0, err
	}
	resumable := workflow.ResumableRuns(runs)
	count := 0
	for _, run := range resumable {
		if ctx.Err() != nil {
			return count, ctx.Err()
		}
		if _, advErr := r.Advance(ctx, run.ID); advErr != nil && !errors.Is(advErr, ErrNotFound) {
			continue
		}
		count++
	}
	return count, nil
}
