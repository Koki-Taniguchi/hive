package workflows

import (
	"context"
	"encoding/json"
	"strings"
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
	if err := store.SaveRun(ctx, pending); err != nil {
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
