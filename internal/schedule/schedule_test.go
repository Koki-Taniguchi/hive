package schedule

import (
	"errors"
	"testing"
	"time"
)

func TestParseCronAndNext(t *testing.T) {
	base := time.Date(2026, 12, 18, 10, 30, 45, 0, time.UTC)

	tests := []struct {
		expr string
		want time.Time
	}{
		{"* * * * *", time.Date(2026, 12, 18, 10, 31, 0, 0, time.UTC)},
		{"*/15 * * * *", time.Date(2026, 12, 18, 10, 45, 0, 0, time.UTC)},
		{"0 9 * * 1-5", time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)}, // Fri 10:30 -> Mon 9:00
		{"0 0 * * 7", time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)},   // Sunday via 7
		{"15,45 11-12/1 * * *", time.Date(2026, 12, 18, 11, 15, 0, 0, time.UTC)},
		{"0 12 25 12 *", time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)},
		{"0 0 1 1 *", time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)},
		{"0 8 19 * 0", time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)}, // DOM or DOW
		{"0 8 25 * 0", time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)}, // Sunday matches before 25th
		{"0 0 29 2 *", time.Date(2028, 2, 29, 0, 0, 0, 0, time.UTC)},  // Leap year
		{"5/20 * * * *", time.Date(2026, 12, 18, 10, 45, 0, 0, time.UTC)},
		{"@hourly", time.Date(2026, 12, 18, 11, 0, 0, 0, time.UTC)},
		{"@daily", time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)},
		{"@midnight", time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)},
		{"@weekly", time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)},
		{"@monthly", time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)},
		{"@yearly", time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)},
		{"@annually", time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)},
	}
	for _, tc := range tests {
		c, err := ParseCron(tc.expr)
		if err != nil {
			t.Fatalf("ParseCron(%q) unexpected error: %v", tc.expr, err)
		}
		if c.String() != tc.expr {
			t.Fatalf("String() = %q, want %q", c.String(), tc.expr)
		}
		got, ok := c.Next(base)
		if !ok {
			t.Fatalf("Next(%q) returned ok=false", tc.expr)
		}
		if !got.Equal(tc.want) {
			t.Errorf("Next(%q) = %v, want %v", tc.expr, got, tc.want)
		}
	}
}

func TestParseCronErrorsAndImpossibleDate(t *testing.T) {
	bad := []string{
		"",
		"   ",
		"* * *",
		"* * * * * *",
		"60 * * * *",
		"* 24 * * *",
		"* * 0 * *",
		"* * * 13 *",
		"* * * * 8",
		"*/0 * * * *",
		"*/-2 * * * *",
		"*/abc * * * *",
		"1,,2 * * * *",
		"10-5 * * * *",
		"1-2-3 * * * *",
		"a-b * * * *",
		"1-b * * * *",
		"abc * * * *",
	}
	for _, expr := range bad {
		if _, err := ParseCron(expr); !errors.Is(err, ErrInvalidCron) {
			t.Errorf("ParseCron(%q) error = %v, want ErrInvalidCron", expr, err)
		}
	}

	c, err := ParseCron("0 0 31 2 *")
	if err != nil {
		t.Fatalf("ParseCron Feb 31 parse err: %v", err)
	}
	if _, ok := c.Next(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)); ok {
		t.Fatal("expected Feb 31 cron to return ok=false")
	}

	if (field{}).has(-1) || (field{}).has(64) {
		t.Fatal("field.has out-of-range should be false")
	}
}

func TestTaskValidationAndComputeNextRun(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

	valid := Task{
		ID:      "sched-1",
		Name:    "Daily triage",
		Project: "/work/hive",
		Prompt:  "Check open issues",
		Kind:    KindCron,
		Cron:    "0 9 * * *",
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid task failed validation: %v", err)
	}
	next, ok, err := ComputeNextRun(valid, now)
	if err != nil || !ok || !next.Equal(time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("ComputeNextRun(cron) = (%v, %v, %v)", next, ok, err)
	}

	intervalTask := valid
	intervalTask.Kind = KindInterval
	intervalTask.Cron = ""
	intervalTask.IntervalSeconds = 300
	next, ok, err = ComputeNextRun(intervalTask, now)
	if err != nil || !ok || !next.Equal(now.Add(5*time.Minute)) {
		t.Fatalf("ComputeNextRun(interval) = (%v, %v, %v)", next, ok, err)
	}

	onceTask := valid
	onceTask.Kind = KindOnce
	onceTask.Cron = ""
	onceTask.RunAt = now.Add(time.Hour)
	next, ok, err = ComputeNextRun(onceTask, now)
	if err != nil || !ok || !next.Equal(onceTask.RunAt) {
		t.Fatalf("ComputeNextRun(once) = (%v, %v, %v)", next, ok, err)
	}
	onceTask.RunCount = 1
	if _, ok, err := ComputeNextRun(onceTask, now); err != nil || ok {
		t.Fatalf("completed once task should return ok=false, got (%v, %v)", ok, err)
	}

	invalidCases := []Task{
		{Name: "x", Project: "/p", Prompt: "hi", Kind: KindInterval, IntervalSeconds: 60},
		{ID: "1", Project: "/p", Prompt: "hi", Kind: KindInterval, IntervalSeconds: 60},
		{ID: "1", Name: "x", Prompt: "hi", Kind: KindInterval, IntervalSeconds: 60},
		{ID: "1", Name: "x", Project: "/p", Kind: KindInterval, IntervalSeconds: 60},
		{ID: "1", Name: "x", Project: "/p", Prompt: "hi", Kind: KindInterval, IntervalSeconds: 60, Target: "bogus"},
		{ID: "1", Name: "x", Project: "/p", Prompt: "hi", Kind: KindInterval, IntervalSeconds: 60, Delivery: "bogus"},
		{ID: "1", Name: "x", Project: "/p", Prompt: "hi", Kind: KindCron, Cron: "bad"},
		{ID: "1", Name: "x", Project: "/p", Prompt: "hi", Kind: KindCron, Cron: "0 0 31 2 *"},
		{ID: "1", Name: "x", Project: "/p", Prompt: "hi", Kind: KindInterval, IntervalSeconds: 5},
		{ID: "1", Name: "x", Project: "/p", Prompt: "hi", Kind: KindOnce},
		{ID: "1", Name: "x", Project: "/p", Prompt: "hi", Kind: "bogus"},
	}
	for i, tc := range invalidCases {
		if err := tc.Validate(); !errors.Is(err, ErrInvalidTask) {
			t.Errorf("case %d: Validate() = %v, want ErrInvalidTask", i, err)
		}
		if _, _, err := ComputeNextRun(tc, now); err == nil {
			t.Errorf("case %d: ComputeNextRun() expected error", i)
		}
	}
}

func TestDueTasksPlanOutcomeAndPatch(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	tasks := []Task{
		{ID: "b", NextRun: now.Add(-time.Minute)},
		{ID: "a", NextRun: now.Add(-time.Minute)},
		{ID: "c", NextRun: now},
		{ID: "paused", NextRun: now.Add(-time.Hour), Paused: true},
		{ID: "future", NextRun: now.Add(time.Minute)},
		{ID: "zero"},
	}
	due := DueTasks(tasks, now)
	if len(due) != 3 || due[0].ID != "a" || due[1].ID != "b" || due[2].ID != "c" {
		t.Fatalf("unexpected due order: %+v", due)
	}

	task := Task{
		ID:              "t1",
		Name:            "Watcher",
		Project:         "/work/hive",
		Prompt:          "Check status",
		Kind:            KindInterval,
		IntervalSeconds: 60,
		Target:          TargetFreshSession,
		Delivery:        DeliverySteerOrStart,
		SilentSettle:    true,
	}
	plan := PlanRun(task, "run-1")
	if plan.ThreadID != "" || !plan.FreshSession || !plan.SteerIfBusy || !plan.SilentSettle {
		t.Fatalf("unexpected plan: %+v", plan)
	}

	// Reply-less success settles silently and binds ThreadID.
	updated, err := ApplyOutcome(task, RunOutcome{ThreadID: "thr-1", Reply: "   "}, now)
	if err != nil {
		t.Fatalf("ApplyOutcome silent: %v", err)
	}
	if updated.LastStatus != StatusSilentSettled || updated.ThreadID != "thr-1" || updated.RunCount != 1 {
		t.Fatalf("unexpected silent outcome: %+v", updated)
	}
	if ShouldNotify(updated, updated.LastStatus) {
		t.Fatal("silent settled task should not notify")
	}
	if !updated.NextRun.Equal(now.Add(time.Minute)) {
		t.Fatalf("expected NextRun +1m, got %v", updated.NextRun)
	}

	// Plan now reuses bound thread.
	plan2 := PlanRun(updated, "run-2")
	if plan2.ThreadID != "thr-1" {
		t.Fatalf("expected bound thread thr-1, got %q", plan2.ThreadID)
	}

	// Non-empty reply notifies.
	updated, err = ApplyOutcome(updated, RunOutcome{ThreadID: "thr-1", Reply: "Found 2 failures", Planned: updated.NextRun}, now.Add(time.Minute))
	if err != nil || updated.LastStatus != StatusOK || !ShouldNotify(updated, updated.LastStatus) {
		t.Fatalf("unexpected ok outcome: %+v err=%v", updated, err)
	}

	// Failure notifies and records LastError.
	updated, err = ApplyOutcome(updated, RunOutcome{Err: "provider timeout", Planned: updated.NextRun}, now.Add(2*time.Minute))
	if err != nil || updated.LastStatus != StatusFailed || updated.LastError != "provider timeout" {
		t.Fatalf("unexpected failed outcome: %+v err=%v", updated, err)
	}

	// One-shot auto-pauses after completion.
	once := Task{
		ID:      "once-1",
		Name:    "One shot",
		Project: "/work/hive",
		Prompt:  "Deploy check",
		Kind:    KindOnce,
		RunAt:   now,
	}
	onceDone, err := ApplyOutcome(once, RunOutcome{ThreadID: "thr-9", Reply: "ok"}, now)
	if err != nil || !onceDone.Paused || !onceDone.NextRun.IsZero() {
		t.Fatalf("expected one-shot paused & zero NextRun: %+v err=%v", onceDone, err)
	}

	// Patch updates fields, resumes, and recalculates NextRun.
	newName := "Renamed"
	newPrompt := "New prompt"
	newProv := "claude"
	newModel := "opus"
	newEffort := "high"
	newMode := "auto"
	newKind := KindCron
	newCron := "@hourly"
	newTarget := TargetReuseThread
	newThread := "thr-42"
	newDelivery := DeliveryQueue
	newSilent := false
	paused := true
	edited, err := ApplyPatch(updated, Patch{
		Name:         &newName,
		Prompt:       &newPrompt,
		Provider:     &newProv,
		Model:        &newModel,
		Effort:       &newEffort,
		Mode:         &newMode,
		Kind:         &newKind,
		Cron:         &newCron,
		Target:       &newTarget,
		ThreadID:     &newThread,
		Delivery:     &newDelivery,
		SilentSettle: &newSilent,
		Paused:       &paused,
	}, now)
	if err != nil {
		t.Fatalf("ApplyPatch failed: %v", err)
	}
	if edited.Name != "Renamed" || edited.Provider != "claude" || edited.ThreadID != "thr-42" || !edited.Paused {
		t.Fatalf("unexpected patched task: %+v", edited)
	}

	// Resume when NextRun is in the past recomputes NextRun.
	edited.NextRun = now.Add(-time.Hour)
	unpaused := false
	resumed, err := ApplyPatch(edited, Patch{Paused: &unpaused}, now)
	if err != nil || resumed.Paused || !resumed.NextRun.After(now) {
		t.Fatalf("expected resumed NextRun > now: %+v err=%v", resumed, err)
	}

	// Patch one-shot RunAt resets RunCount so it can run again.
	future := now.Add(2 * time.Hour)
	rearmed, err := ApplyPatch(onceDone, Patch{RunAt: &future, Paused: &unpaused}, now)
	if err != nil || rearmed.RunCount != 0 || !rearmed.NextRun.Equal(future) {
		t.Fatalf("expected rearmed once task: %+v err=%v", rearmed, err)
	}

	// Patch interval and invalid patch error path.
	badInt := int64(1)
	if _, err := ApplyPatch(updated, Patch{IntervalSeconds: &badInt}, now); err == nil {
		t.Fatal("expected invalid interval patch to fail")
	}
	badTask := Task{ID: "x", Name: "x", Project: "/p", Prompt: "x", Kind: "bogus"}
	if _, err := ApplyOutcome(badTask, RunOutcome{Reply: "ok"}, now); err == nil {
		t.Fatal("expected ApplyOutcome on invalid task to fail")
	}
}

func TestTaskMovedDuringARunKeepsItsNewTime(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	later := now.Add(3 * time.Hour)
	base := Task{ID: "t", Name: "n", Project: "/p", Prompt: "x", Kind: KindOnce, RunAt: now, NextRun: now}
	for _, slot := range []time.Time{now, {}} { // by the plan, or on request
		moved, err := ApplyPatch(base, Patch{RunAt: &later}, now.Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		got, err := ApplyOutcome(moved, RunOutcome{Reply: "ok", Slot: slot, Planned: base.NextRun}, now.Add(time.Hour))
		if err != nil || !got.NextRun.Equal(later) || got.Paused || got.RunCount != 0 || got.LastStatus != StatusOK {
			t.Errorf("slot %v: %+v %v", slot, got, err)
		}
	}

	repeated := base
	repeated.Kind, repeated.IntervalSeconds, repeated.RunAt = KindInterval, 60, time.Time{}
	every := int64(7200)
	moved, err := ApplyPatch(repeated, Patch{IntervalSeconds: &every}, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	got, err := ApplyOutcome(moved, RunOutcome{Reply: "ok", Slot: now, Planned: now}, now.Add(time.Hour))
	if err != nil || !got.NextRun.Equal(now.Add(2*time.Hour+time.Minute)) || got.RunCount != 1 {
		t.Errorf("%+v %v", got, err)
	}
}
