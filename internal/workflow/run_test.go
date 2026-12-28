package workflow

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)

func at(minutes int) time.Time { return t0.Add(time.Duration(minutes) * time.Minute) }

func mustStart(t *testing.T, def Definition) Run {
	t.Helper()
	run, err := StartRun(def, "r1", "thread-1", map[string]any{"issue": "#7"}, 0, t0)
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func mustApply(t *testing.T, def Definition, run Run, res StepResult, now time.Time) Run {
	t.Helper()
	next, err := ApplyStepResult(def, run, run.CurrentStep, res, now)
	if err != nil {
		t.Fatal(err)
	}
	return next
}

func expectAction(t *testing.T, def Definition, run Run, wantID string, wantIdx int, want ActionKind) {
	t.Helper()
	step, idx, action := NextAction(def, run)
	if step.ID != wantID || idx != wantIdx || action != want {
		t.Fatalf("NextAction = %q %d %s, want %q %d %s", step.ID, idx, action, wantID, wantIdx, want)
	}
}

func TestStartRun(t *testing.T) {
	def := validDef()
	initial := map[string]any{"issue": "#7"}
	run, err := StartRun(def, "r1", "thread-1", initial, 0, t0)
	if err != nil {
		t.Fatal(err)
	}
	want := Run{
		ID: "r1", WorkflowID: "wf", Project: "p", Target: "thread-1", Tags: []string{"ci"},
		Status: RunPending, State: map[string]any{"issue": "#7"}, CreatedAt: t0, UpdatedAt: t0,
	}
	if !reflect.DeepEqual(run, want) {
		t.Fatalf("run = %+v", run)
	}
	initial["issue"] = "changed"
	def.Tags[0] = "changed"
	if run.State["issue"] != "#7" || run.Tags[0] != "ci" {
		t.Fatal("run shares the caller's state or tags")
	}

	run, err = StartRun(validDef(), "r2", "", nil, 0, t0)
	if err != nil || run.State == nil || len(run.State) != 0 {
		t.Fatalf("nil initial state: %v %#v", err, run.State)
	}

	approvalFirst := validDef()
	approvalFirst.Steps = approvalFirst.Steps[2:]
	if run, _ := StartRun(approvalFirst, "r3", "", nil, 0, t0); run.Status != RunWaitingApproval {
		t.Fatalf("approval first: %s", run.Status)
	}
}

func TestStartRunRejects(t *testing.T) {
	invalid := validDef()
	invalid.Steps = nil
	if _, err := StartRun(invalid, "r1", "", nil, 0, t0); !errors.Is(err, ErrInvalidDefinition) {
		t.Fatal(err)
	}
	if _, err := StartRun(validDef(), " ", "", nil, 0, t0); !errors.Is(err, ErrInvalidRun) {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		max, active int
		ok          bool
	}{
		{0, 0, true}, {0, 1, false}, {1, 1, false}, {2, 1, true}, {2, 2, false}, {2, 5, false},
	} {
		def := validDef()
		def.MaxConcurrency = tc.max
		_, err := StartRun(def, "r1", "", nil, tc.active, t0)
		if tc.ok != (err == nil) || (err != nil && !errors.Is(err, ErrConcurrencyLimit)) {
			t.Errorf("max %d active %d: %v", tc.max, tc.active, err)
		}
	}
}

func TestRunToCompletion(t *testing.T) {
	def := validDef()
	run := mustStart(t, def)
	expectAction(t, def, run, "plan", 0, ActionExecute)

	before := run
	run = mustApply(t, def, run, StepResult{Output: "the plan"}, at(1))
	if run.Status != RunRunning || run.CurrentStep != 1 || run.State["plan"] != "the plan" || run.UpdatedAt != at(1) {
		t.Fatalf("after plan: %+v", run)
	}
	if !reflect.DeepEqual(run.StepRuns, []StepRun{{StepID: "plan", Attempt: 1, Status: RunCompleted, Output: "the plan", StartedAt: t0, EndedAt: at(1)}}) {
		t.Fatalf("step runs: %+v", run.StepRuns)
	}
	if before.StepRuns != nil || len(before.State) != 1 {
		t.Fatal("ApplyStepResult changed its input")
	}
	expectAction(t, def, run, "check", 1, ActionExecute)

	check := map[string]any{"passed": true}
	run = mustApply(t, def, run, StepResult{Output: check}, at(2))
	if run.Status != RunWaitingApproval || run.CurrentStep != 2 || !reflect.DeepEqual(run.State["check"], check) {
		t.Fatalf("after check: %+v", run)
	}
	expectAction(t, def, run, "ok", 2, ActionWaitApproval)
	if ResumableRuns([]Run{run}) != nil {
		t.Fatal("a run waiting for approval is not resumable")
	}

	waiting := run
	run, err := ResolveApproval(def, run, true, "yes", at(5))
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != RunRunning || run.CurrentStep != 3 || run.State["decision"] != "yes" {
		t.Fatalf("after approval: %+v", run)
	}
	if got := run.StepRuns[2]; !reflect.DeepEqual(got, StepRun{StepID: "ok", Attempt: 1, Status: RunCompleted, Answer: "yes", StartedAt: at(2), EndedAt: at(5)}) {
		t.Fatalf("approval record: %+v", got)
	}
	if len(waiting.StepRuns) != 2 || waiting.State["decision"] != nil {
		t.Fatal("ResolveApproval changed its input")
	}
	if got := RenderTemplate(def.Steps[3].Prompt, run.State); got != "Ship yes" {
		t.Fatal(got)
	}

	run = mustApply(t, def, run, StepResult{Output: "shipped"}, at(6))
	if run.Status != RunCompleted || run.CompletedAt != at(6) || run.CurrentStep != 4 || len(run.StepRuns) != 4 {
		t.Fatalf("completed: %+v", run)
	}
	if _, ok := run.State[""]; ok {
		t.Fatal("a step without OutputKey wrote state")
	}
	expectAction(t, def, run, "", -1, ActionDone)
}

func TestRetriesAndFailurePolicies(t *testing.T) {
	failing := func(retries int, policy FailurePolicy) (Definition, Run) {
		def := validDef()
		def.Steps[0].Retries = retries
		def.Steps[0].OnFailure = policy
		return def, mustStart(t, def)
	}
	boom := StepResult{Output: "partial", Err: "boom"}

	def, run := failing(1, OnFailStop)
	run = mustApply(t, def, run, boom, at(1))
	if run.Status != RunRunning || run.CurrentStep != 0 || run.LastError != `step "plan" attempt 1: boom` {
		t.Fatalf("first failure: %+v", run)
	}
	if _, ok := run.State["plan"]; ok {
		t.Fatal("a failed step wrote its output")
	}
	expectAction(t, def, run, "plan", 0, ActionExecute)
	run = mustApply(t, def, run, boom, at(2))
	if run.Status != RunFailed || run.LastError != `step "plan" attempt 2: boom` || !run.CompletedAt.IsZero() {
		t.Fatalf("retries used up: %+v", run)
	}
	want := []StepRun{
		{StepID: "plan", Attempt: 1, Status: RunFailed, Output: "partial", Error: "boom", StartedAt: t0, EndedAt: at(1)},
		{StepID: "plan", Attempt: 2, Status: RunFailed, Output: "partial", Error: "boom", StartedAt: at(1), EndedAt: at(2)},
	}
	if !reflect.DeepEqual(run.StepRuns, want) {
		t.Fatalf("step runs: %+v", run.StepRuns)
	}
	expectAction(t, def, run, "", -1, ActionStopped)

	def, run = failing(0, "")
	if run = mustApply(t, def, run, boom, at(1)); run.Status != RunFailed {
		t.Fatalf("empty policy: %s", run.Status)
	}

	def, run = failing(0, OnFailPause)
	run = mustApply(t, def, run, boom, at(1))
	if run.Status != RunPaused || run.CurrentStep != 0 {
		t.Fatalf("pause: %+v", run)
	}
	expectAction(t, def, run, "", -1, ActionStopped)
	run, err := ResumeRun(run, at(2))
	if err != nil || run.Status != RunRunning {
		t.Fatal(err, run.Status)
	}
	if run = mustApply(t, def, run, boom, at(3)); run.Status != RunPaused || run.StepRuns[1].Attempt != 2 {
		t.Fatalf("a resumed step gets one more attempt: %+v", run)
	}
	run, _ = ResumeRun(run, at(4))
	if run = mustApply(t, def, run, StepResult{Output: "fixed"}, at(5)); run.Status != RunRunning || run.CurrentStep != 1 || run.State["plan"] != "fixed" {
		t.Fatalf("after recovery: %+v", run)
	}

	def, run = failing(0, OnFailContinue)
	run = mustApply(t, def, run, boom, at(1))
	if run.Status != RunRunning || run.CurrentStep != 1 || run.LastError == "" {
		t.Fatalf("continue: %+v", run)
	}
	def.Steps = def.Steps[:1]
	run = mustStart(t, def)
	if run = mustApply(t, def, run, boom, at(1)); run.Status != RunCompleted || run.CompletedAt != at(1) {
		t.Fatalf("continue past the last step: %+v", run)
	}
}

func TestApplyStepResultRejects(t *testing.T) {
	def := validDef()
	base := mustStart(t, def)
	cases := []struct {
		name   string
		mutate func(*Run)
		idx    int
		want   error
		text   string
	}{
		{"waiting", func(r *Run) { r.Status = RunWaitingApproval }, 0, ErrInvalidTransition, "is waiting_approval"},
		{"paused", func(r *Run) { r.Status = RunPaused }, 0, ErrInvalidTransition, "is paused"},
		{"completed", func(r *Run) { r.Status = RunCompleted }, 0, ErrInvalidTransition, "is completed"},
		{"other workflow", func(r *Run) { r.WorkflowID = "other" }, 0, ErrInvalidRun, `belongs to workflow "other"`},
		{"past the end", func(r *Run) { r.CurrentStep = 4 }, 4, ErrInvalidRun, "has no step 4"},
		{"negative", func(r *Run) { r.CurrentStep = -1 }, -1, ErrInvalidRun, "has no step -1"},
		{"stale result", func(r *Run) { r.CurrentStep = 1 }, 0, ErrInvalidRun, "result for step 0"},
		{"approval step", func(r *Run) { r.CurrentStep = 2; r.Status = RunRunning }, 2, ErrInvalidRun, "waits for approval"},
	}
	for _, tc := range cases {
		run := base
		tc.mutate(&run)
		got, err := ApplyStepResult(def, run, tc.idx, StepResult{Output: "x"}, at(1))
		if !errors.Is(err, tc.want) || !strings.Contains(err.Error(), tc.text) {
			t.Errorf("%s: %v", tc.name, err)
		}
		if !reflect.DeepEqual(got, run) {
			t.Errorf("%s: run changed on error", tc.name)
		}
	}
}

func TestResolveApproval(t *testing.T) {
	def := validDef()
	def.Steps = append(def.Steps[2:3], Step{ID: "again", Kind: StepApproval, Question: "Really?"})
	run := mustStart(t, def)

	if _, err := ResolveApproval(def, run, true, "maybe", at(1)); !errors.Is(err, ErrInvalidRun) || !strings.Contains(err.Error(), `"maybe" is not one of`) {
		t.Fatal(err)
	}
	run, err := ResolveApproval(def, run, true, "later", at(1))
	if err != nil || run.Status != RunWaitingApproval || run.CurrentStep != 1 || run.State["decision"] != "later" {
		t.Fatalf("consecutive approval: %v %+v", err, run)
	}
	done, err := ResolveApproval(def, run, true, "", at(2))
	if err != nil || done.Status != RunCompleted || done.CompletedAt != at(2) || !reflect.DeepEqual(done.State, map[string]any{"issue": "#7", "decision": "later"}) {
		t.Fatalf("free answer on the last step: %v %+v", err, done)
	}

	rejected, err := ResolveApproval(def, run, false, "not now", at(3))
	if err != nil {
		t.Fatal(err)
	}
	if rejected.Status != RunFailed || rejected.CurrentStep != 1 || rejected.LastError != `step "again": approval rejected` {
		t.Fatalf("rejected: %+v", rejected)
	}
	if got := rejected.StepRuns[1]; !reflect.DeepEqual(got, StepRun{StepID: "again", Attempt: 1, Status: RunFailed, Answer: "not now", Error: "approval rejected", StartedAt: at(1), EndedAt: at(3)}) {
		t.Fatalf("rejection record: %+v", got)
	}
	expectAction(t, def, rejected, "", -1, ActionStopped)

	full := validDef()
	waiting := mustStart(t, full)
	waiting.Status = RunWaitingApproval
	cases := []struct {
		name   string
		mutate func(*Run)
		want   error
		text   string
	}{
		{"running", func(r *Run) { r.Status = RunRunning; r.CurrentStep = 2 }, ErrInvalidTransition, "not waiting_approval"},
		{"other workflow", func(r *Run) { r.WorkflowID = "other"; r.CurrentStep = 2 }, ErrInvalidRun, "belongs to workflow"},
		{"not an approval step", func(*Run) {}, ErrInvalidRun, `step "plan" is not an approval step`},
	}
	for _, tc := range cases {
		run := waiting
		tc.mutate(&run)
		got, err := ResolveApproval(full, run, true, "yes", at(1))
		if !errors.Is(err, tc.want) || !strings.Contains(err.Error(), tc.text) {
			t.Errorf("%s: %v", tc.name, err)
		}
		if !reflect.DeepEqual(got, run) {
			t.Errorf("%s: run changed on error", tc.name)
		}
	}
}

func TestPauseResumeCancel(t *testing.T) {
	all := []RunStatus{RunPending, RunRunning, RunWaitingApproval, RunPaused, RunCompleted, RunFailed, RunCancelled}
	ops := []struct {
		name string
		op   func(Run, time.Time) (Run, error)
		to   RunStatus
		from []RunStatus
	}{
		{"pause", PauseRun, RunPaused, []RunStatus{RunPending, RunRunning}},
		{"resume", ResumeRun, RunRunning, []RunStatus{RunPaused}},
		{"cancel", CancelRun, RunCancelled, []RunStatus{RunPending, RunRunning, RunWaitingApproval, RunPaused}},
	}
	for _, o := range ops {
		for _, status := range all {
			run := Run{ID: "r1", Status: status, UpdatedAt: t0}
			got, err := o.op(run, at(1))
			if slices.Contains(o.from, status) {
				if err != nil || got.Status != o.to || got.UpdatedAt != at(1) {
					t.Errorf("%s from %s: %v %+v", o.name, status, err, got)
				}
				continue
			}
			if !errors.Is(err, ErrInvalidTransition) || !strings.Contains(err.Error(), "from "+string(status)+" to "+string(o.to)) || !reflect.DeepEqual(got, run) {
				t.Errorf("%s from %s: %v %+v", o.name, status, err, got)
			}
		}
	}
	run := mustStart(t, validDef())
	run, _ = PauseRun(run, at(1))
	if _, err := ApplyStepResult(validDef(), run, 0, StepResult{}, at(2)); !errors.Is(err, ErrInvalidTransition) {
		t.Fatal("a paused run accepted a step result")
	}
}

func TestNextAction(t *testing.T) {
	def := validDef()
	for _, tc := range []struct {
		status RunStatus
		step   int
		id     string
		idx    int
		want   ActionKind
	}{
		{RunPending, 0, "plan", 0, ActionExecute},
		{RunRunning, 1, "check", 1, ActionExecute},
		{RunRunning, 2, "ok", 2, ActionWaitApproval},
		{RunWaitingApproval, 2, "ok", 2, ActionWaitApproval},
		{RunWaitingApproval, 1, "check", 1, ActionWaitApproval}, // was an approval step
		{RunRunning, 4, "", -1, ActionDone},
		{RunCompleted, 4, "", -1, ActionDone},
		{RunCompleted, 1, "", -1, ActionDone},
		{RunPaused, 1, "", -1, ActionStopped},
		{RunFailed, 1, "", -1, ActionStopped},
		{RunCancelled, 4, "", -1, ActionStopped},
	} {
		expectAction(t, def, Run{Status: tc.status, CurrentStep: tc.step}, tc.id, tc.idx, tc.want)
	}
}

func TestResumableRuns(t *testing.T) {
	runs := []Run{
		{ID: "b", Status: RunRunning, CreatedAt: at(1)},
		{ID: "done", Status: RunCompleted, CreatedAt: at(0)},
		{ID: "a", Status: RunPending, CreatedAt: at(1)},
		{ID: "z", Status: RunRunning, CreatedAt: at(0)},
		{ID: "wait", Status: RunWaitingApproval, CreatedAt: at(0)},
		{ID: "p", Status: RunPaused, CreatedAt: at(0)},
		{ID: "f", Status: RunFailed, CreatedAt: at(0)},
		{ID: "c", Status: RunCancelled, CreatedAt: at(0)},
	}
	var ids []string
	for _, r := range ResumableRuns(runs) {
		ids = append(ids, r.ID)
	}
	if !slices.Equal(ids, []string{"z", "a", "b"}) {
		t.Fatal(ids)
	}
	if runs[0].ID != "b" || runs[2].ID != "a" {
		t.Fatal("ResumableRuns reordered its input")
	}
	if ResumableRuns(nil) != nil {
		t.Fatal("no runs")
	}
}

func TestFailRunEndsOnlyARunningRun(t *testing.T) {
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	run, err := FailRun(Run{ID: "r", Status: RunRunning}, "not saved", now)
	if err != nil || run.Status != RunFailed || run.LastError != "not saved" || !run.UpdatedAt.Equal(now) || len(ResumableRuns([]Run{run})) != 0 {
		t.Fatal(run, err)
	}
	if run, err = FailRun(Run{ID: "r", Status: RunCancelled}, "not saved", now); !errors.Is(err, ErrInvalidTransition) || run.Status != RunCancelled || run.LastError != "" {
		t.Fatal(run, err)
	}
}
