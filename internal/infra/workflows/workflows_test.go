package workflows

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/infra/automation"
	"github.com/Koki-Taniguchi/hive/internal/workflow"
)

type fakeDisp struct {
	prompts []string
	reply   string
}

func (f *fakeDisp) Dispatch(_ context.Context, req automation.DispatchRequest) (automation.DispatchResult, error) {
	f.prompts = append(f.prompts, req.Prompt)
	return automation.DispatchResult{ThreadID: "thr-wf", Reply: f.reply}, nil
}

func TestWorkflowStoreRunnerApprovalAndRestartRecovery(t *testing.T) {
	home := t.TempDir()
	store := NewStore(home)
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	def, err := store.SaveDefinition(ctx, workflow.Definition{
		ID:             "wf-release",
		Name:           "Release pipeline",
		Project:        "/work/hive",
		MaxConcurrency: 2,
		Triggers:       []workflow.TriggerKind{workflow.TriggerManual},
		Steps: []workflow.Step{
			{ID: "check", Kind: workflow.StepCode, Command: "check.sh", OutputKey: "checks"},
			{ID: "gate", Kind: workflow.StepApproval, Question: "Deploy to prod?", OutputKey: "approval"},
			{ID: "announce", Kind: workflow.StepAgent, Prompt: "Release {{env}} (checks={{checks.status}}, note={{approval}})", OutputKey: "final"},
		},
	}, now)
	if err != nil {
		t.Fatalf("SaveDefinition: %v", err)
	}

	disp := &fakeDisp{reply: "Release announced"}
	runner := Runner{
		Store:    store,
		Dispatch: disp,
		Now:      func() time.Time { return now },
		ExecCode: func(_ context.Context, _ string, _ string, _ []string, stdinJSON []byte) ([]byte, error) {
			var in map[string]any
			if err := json.Unmarshal(stdinJSON, &in); err != nil {
				t.Errorf("code step received invalid json: %v", err)
			}
			return []byte(`{"status":"green"}`), nil
		},
	}

	// Start executes step 1 (code) and pauses at step 2 (approval).
	run, err := runner.Start(ctx, def.ID, "prod", map[string]any{"env": "production"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if run.Status != workflow.RunWaitingApproval || run.CurrentStep != 1 {
		t.Fatalf("expected waiting_approval at step 1: %+v", run)
	}

	// Approve resumes from step 2 and completes step 3 (agent) with templated shared state!
	done, err := runner.Approve(ctx, run.ID, true, "ship it")
	if err != nil {
		t.Fatalf("Approve: %v", err)
	}
	if done.Status != workflow.RunCompleted || len(disp.prompts) != 1 {
		t.Fatalf("expected completed run: %+v prompts=%v", done, disp.prompts)
	}
	if !strings.Contains(disp.prompts[0], "production") || !strings.Contains(disp.prompts[0], "green") || !strings.Contains(disp.prompts[0], "ship it") {
		t.Fatalf("unexpected rendered prompt: %q", disp.prompts[0])
	}

	// Simulate server restart with a pending run -> RecoverInterrupted resumes it!
	def2, _ := store.SaveDefinition(ctx, workflow.Definition{
		ID:      "wf-simple",
		Name:    "Simple",
		Project: "/work/hive",
		Steps:   []workflow.Step{{ID: "s1", Kind: workflow.StepAgent, Prompt: "Hello", OutputKey: "out"}},
	}, now)
	pending, err := workflow.StartRun(def2, "wfr-restart", "", nil, 0, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddRun(ctx, def2.ID, func(int) (workflow.Run, error) { return pending, nil }); err != nil {
		t.Fatal(err)
	}
	recovered, err := runner.RecoverInterrupted(ctx)
	if err != nil || recovered != 1 {
		t.Fatalf("RecoverInterrupted = (%d, %v), want (1, nil)", recovered, err)
	}
	after, _, _ := store.GetRun("wfr-restart")
	if after.Status != workflow.RunCompleted {
		t.Fatalf("expected recovered run completed, got %s", after.Status)
	}
}

// steps saves a workflow of code steps without an approval.
func steps(t *testing.T, store Store, all ...workflow.Step) workflow.Definition {
	t.Helper()
	def, err := store.SaveDefinition(t.Context(), workflow.Definition{ID: "wf", Name: "Steps", Project: t.TempDir(), MaxConcurrency: 9, Steps: all}, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	return def
}

func onlyRun(t *testing.T, store Store) workflow.Run {
	t.Helper()
	runs, err := store.ListRuns("")
	if err != nil || len(runs) != 1 {
		t.Fatal(runs, err)
	}
	return runs[0]
}

func TestStoppingARunDuringAStep(t *testing.T) {
	for _, want := range []workflow.RunStatus{workflow.RunCancelled, workflow.RunPaused} {
		store := NewStore(t.TempDir())
		def := steps(t, store, workflow.Step{ID: "one", Kind: workflow.StepCode, Command: "one"}, workflow.Step{ID: "two", Kind: workflow.StepCode, Command: "two"})
		var ran []string
		runner := Runner{Store: store}
		runner.ExecCode = func(ctx context.Context, _, command string, _ []string, _ []byte) ([]byte, error) {
			if ran = append(ran, command); len(ran) > 1 {
				return nil, nil
			}
			stop := runner.Cancel
			if want == workflow.RunPaused {
				stop = runner.Pause
			}
			_, err := stop(ctx, onlyRun(t, store).ID)
			return nil, err
		}
		run, err := runner.Start(t.Context(), def.ID, "", nil)
		if err != nil || run.Status != want || onlyRun(t, store).Status != want || len(ran) != 1 {
			t.Errorf("%s: returned %s, stored %s, ran %v, %v", want, run.Status, onlyRun(t, store).Status, ran, err)
		}
	}
}

// The runner that executes the step keeps the run, so resuming it does not
// repeat the step.
func TestResumingDuringAStepLeavesOneRunner(t *testing.T) {
	store := NewStore(t.TempDir())
	def := steps(t, store, workflow.Step{ID: "one", Kind: workflow.StepCode, Command: "one"}, workflow.Step{ID: "two", Kind: workflow.StepCode, Command: "two"})
	var ran []string
	var resumed sync.WaitGroup
	runner := Runner{Store: store}
	runner.ExecCode = func(ctx context.Context, _, command string, _ []string, _ []byte) ([]byte, error) {
		if ran = append(ran, command); len(ran) > 1 {
			return nil, nil
		}
		id := onlyRun(t, store).ID
		if _, err := runner.Pause(ctx, id); err != nil {
			t.Error(err)
		}
		resumed.Go(func() {
			if run, err := runner.Resume(t.Context(), id); err != nil || run.Status != workflow.RunCompleted {
				t.Errorf("resume returned %s: %v", run.Status, err)
			}
		})
		for onlyRun(t, store).Status == workflow.RunPaused {
			time.Sleep(time.Millisecond)
		}
		return nil, nil
	}
	if _, err := runner.Start(t.Context(), def.ID, "", nil); err != nil {
		t.Fatal(err)
	}
	resumed.Wait()
	if run := onlyRun(t, store); run.Status != workflow.RunCompleted || len(run.StepRuns) != 2 || strings.Join(ran, " ") != "one two" {
		t.Fatalf("ran %v: %+v", ran, run)
	}
}

func TestLargeStepOutputFailsTheStep(t *testing.T) {
	for _, script := range []string{"head -c 1048576 /dev/zero | tr '\\0' x", "head -c 1048576 /dev/zero | tr '\\0' x >&2"} {
		store := NewStore(t.TempDir())
		def := steps(t, store, workflow.Step{ID: "big", Kind: workflow.StepCode, Command: "/bin/sh", Args: []string{"-c", script}, OutputKey: "out"})
		run, err := (Runner{Store: store}).Start(t.Context(), def.ID, "", nil)
		if err != nil || run.Status != workflow.RunFailed || !strings.Contains(run.LastError, "output exceeds 256 KiB") || len(run.LastError) > 200 {
			t.Errorf("%s: %s %.200s %v", script, run.Status, run.LastError, err)
		}
		if stored := onlyRun(t, store); stored.Status != workflow.RunFailed {
			t.Errorf("%s: stored as %s", script, stored.Status)
		}
	}
}

func TestStepWithUnsavedResultDoesNotRunAgain(t *testing.T) {
	store := NewStore(t.TempDir())
	def := steps(t, store, workflow.Step{ID: "big", Kind: workflow.StepCode, Command: "big", Retries: 3})
	ran := 0
	runner := Runner{Store: store, ExecCode: func(context.Context, string, string, []string, []byte) ([]byte, error) {
		ran++
		return bytes.Repeat([]byte("x"), 2<<20), nil
	}}
	run, startErr := runner.Start(t.Context(), def.ID, "", nil)
	if _, err := runner.RecoverInterrupted(t.Context()); err != nil {
		t.Fatal(err)
	}
	if stored := onlyRun(t, store); ran != 1 || startErr != nil || run.Status != workflow.RunFailed || stored.Status != workflow.RunFailed || !strings.Contains(stored.LastError, "could not be saved") {
		t.Fatalf("ran %d times, returned %s (%v), stored %s: %s", ran, run.Status, startErr, stored.Status, stored.LastError)
	}
}

// A server that stops keeps what a finished step returned and repeats only a
// step that it interrupted.
func TestStoppingServerKeepsFinishedSteps(t *testing.T) {
	for _, finished := range []bool{true, false} {
		store := NewStore(t.TempDir())
		def := steps(t, store, workflow.Step{ID: "one", Kind: workflow.StepCode, Command: "one"}, workflow.Step{ID: "two", Kind: workflow.StepCode, Command: "two"})
		ctx, stop := context.WithCancel(t.Context())
		runner := Runner{Store: store, ExecCode: func(context.Context, string, string, []string, []byte) ([]byte, error) {
			stop()
			if !finished {
				return nil, context.Canceled
			}
			return nil, nil
		}}
		_, err := runner.Start(ctx, def.ID, "", nil)
		want := 0
		if finished {
			want = 1
		}
		if run := onlyRun(t, store); !errors.Is(err, context.Canceled) || run.Status != workflow.RunRunning || run.CurrentStep != want || len(run.StepRuns) != want {
			t.Errorf("finished=%v: %v %+v", finished, err, run)
		}
	}
}

func TestStepErrorsAreRedacted(t *testing.T) {
	const value = "demo-only-123456"
	store := NewStore(t.TempDir())
	def := steps(t, store, workflow.Step{ID: "bad", Kind: workflow.StepCode, Command: "/bin/sh", Args: []string{"-c", `printf 'refused\naccess_\033[0mtoken=%s\n' "$0" >&2; exit 1`, value}})
	run, err := (Runner{Store: store}).Start(t.Context(), def.ID, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []workflow.Run{run, onlyRun(t, store)} {
		if text := fmt.Sprint(r); strings.Contains(text, value) || !strings.Contains(r.LastError, "refused\naccess_token=[REDACTED]") {
			t.Errorf("%q", text)
		}
	}
}
