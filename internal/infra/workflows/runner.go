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
	"github.com/Koki-Taniguchi/hive/internal/workflow"
)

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

func (r Runner) runCode(ctx context.Context, project, command string, args []string, stdinJSON []byte) ([]byte, error) {
	if r.ExecCode != nil {
		return r.ExecCode(ctx, project, command, args, stdinJSON)
	}
	cmd := exec.CommandContext(ctx, command, args...)
	if project != "" {
		cmd.Dir = project
	}
	cmd.Stdin = bytes.NewReader(stdinJSON)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("%s: %s", command, msg)
	}
	return stdout.Bytes(), nil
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
			run.Status = workflow.RunRunning
			run.UpdatedAt = r.now()
			if err := r.Store.SaveRun(ctx, run); err != nil {
				return run, err
			}
		}
		res := r.executeStep(ctx, run, step)
		next, applyErr := workflow.ApplyStepResult(def, run, idx, res, r.now())
		if applyErr != nil {
			return run, applyErr
		}
		run = next
		if err := r.Store.SaveRun(ctx, run); err != nil {
			return run, err
		}
	}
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
			return workflow.StepResult{Err: err.Error()}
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
			return workflow.StepResult{Err: err.Error()}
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
	next, err := workflow.ResolveApproval(def, run, approved, answer, r.now())
	if err != nil {
		return run, err
	}
	if err := r.Store.SaveRun(ctx, next); err != nil {
		return next, err
	}
	if !approved {
		return next, nil
	}
	return r.Advance(ctx, next.ID)
}

func (r Runner) Pause(ctx context.Context, runID string) (workflow.Run, error) {
	run, ok, err := r.Store.GetRun(runID)
	if err != nil {
		return workflow.Run{}, err
	}
	if !ok {
		return workflow.Run{}, ErrNotFound
	}
	next, err := workflow.PauseRun(run, r.now())
	if err != nil {
		return run, err
	}
	return next, r.Store.SaveRun(ctx, next)
}

func (r Runner) Resume(ctx context.Context, runID string) (workflow.Run, error) {
	run, ok, err := r.Store.GetRun(runID)
	if err != nil {
		return workflow.Run{}, err
	}
	if !ok {
		return workflow.Run{}, ErrNotFound
	}
	next, err := workflow.ResumeRun(run, r.now())
	if err != nil {
		return run, err
	}
	if err := r.Store.SaveRun(ctx, next); err != nil {
		return next, err
	}
	return r.Advance(ctx, next.ID)
}

func (r Runner) Cancel(ctx context.Context, runID string) (workflow.Run, error) {
	run, ok, err := r.Store.GetRun(runID)
	if err != nil {
		return workflow.Run{}, err
	}
	if !ok {
		return workflow.Run{}, ErrNotFound
	}
	next, err := workflow.CancelRun(run, r.now())
	if err != nil {
		return run, err
	}
	return next, r.Store.SaveRun(ctx, next)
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
