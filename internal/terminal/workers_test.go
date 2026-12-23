package terminal

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

func TestWorkerTrackerDockTagsAndSummary(t *testing.T) {
	now := time.Unix(1000, 0)
	wt := newWorkerTracker(func() time.Time { return now })
	st := style{on: true}

	// Nil tracker is safe.
	var nilWT *workerTracker
	nilWT.observe(activity.Event{})
	if nilWT.activeCount() != 0 || nilWT.summaryNote() != "" || len(nilWT.dockLines(st, 80)) != 0 || nilWT.tagFor(st, 1) != "" {
		t.Fatal("nil workerTracker should be no-op")
	}

	// Start 7 workers to exercise color rotation and max-6 dock overflow.
	wt.observe(activity.Event{Item: activity.Item{Number: 10001, Kind: activity.Delegate, State: activity.Running}, Input: "[coding:internal/agent] claude/claude-opus-5-6 [high] · implement paths"})
	// Single worker does not get a multi-worker tag yet.
	if wt.tagFor(st, 10001) != "" {
		t.Fatalf("single worker should not be tagged, got %q", wt.tagFor(st, 10001))
	}
	wt.observe(activity.Event{Item: activity.Item{Number: 10002, Kind: activity.Delegate, State: activity.Running}, Input: "[coding:internal/mcp] claude/claude-opus-5-6 · schema"})
	wt.observe(activity.Event{Item: activity.Item{Number: 10003, Kind: activity.Delegate, State: activity.Running}, Input: "[review] codex/gpt-6.3-astra · audit"})
	wt.observe(activity.Event{Item: activity.Item{Number: 10004, Kind: activity.Delegate, State: activity.Running}, Input: "agy/gemini-4-neon · task4"})
	wt.observe(activity.Event{Item: activity.Item{Number: 10005, Kind: activity.Delegate, State: activity.Running}, Input: ""})
	wt.observe(activity.Event{Item: activity.Item{Number: 10006, Kind: activity.Delegate, State: activity.Running}, Input: "[search] agy/gemini-4-hydrogen · docs"})
	wt.observe(activity.Event{Item: activity.Item{Number: 10007, Kind: activity.Delegate, State: activity.Running}, Input: "[writer] agy/gemini-4-hydrogen · readme"})

	if wt.activeCount() != 7 || !wt.multiWorker() {
		t.Fatalf("active=%d multi=%v", wt.activeCount(), wt.multiWorker())
	}
	if tag := withoutSGR(wt.tagFor(st, 10001)); tag != "#1" {
		t.Fatalf("tag 10001 = %q", tag)
	}
	if wt.tagFor(st, 99999) != "" {
		t.Fatal("unknown worker should return empty tag")
	}

	// Fallback, child tool, child thinking, completion with out-of-scope, merge, conflict, interrupt, fail.
	wt.observe(activity.Event{Item: activity.Item{Number: 10001, Kind: activity.Delegate, State: activity.Running}, Tool: "delegate_fallback", Delta: true, Output: "agy/gemini-4-neon -> claude/claude-opus-5-6"})
	wt.observe(activity.Event{Parent: 10001, Item: activity.Item{Number: 10001001, Kind: activity.Command, State: activity.Running}, Tool: "Bash", Input: "go test ./internal/agent"})
	wt.observe(activity.Event{Parent: 10002, Tool: "thinking", Delta: true, Output: "Checking schema"})
	wt.observe(activity.Event{Parent: 99999, Tool: "thinking", Delta: true, Output: "ignored"})

	now = now.Add(12 * time.Second)
	wt.observe(activity.Event{Item: activity.Item{Number: 10001, Kind: activity.Delegate, State: activity.Completed}, Output: "+2 files · out of scope: README.md"})
	wt.observe(activity.Event{Parent: 10001, Item: activity.Item{Number: 10010, Kind: activity.Other, State: activity.Completed}, Tool: "merge_agent", Output: "merged 2 files · cleaned"})
	wt.observe(activity.Event{Item: activity.Item{Number: 10002, Kind: activity.Delegate, State: activity.Completed}, Output: "+1 file"})
	wt.observe(activity.Event{Parent: 10002, Item: activity.Item{Number: 10011, Kind: activity.Other, State: activity.Failed}, Tool: "merge_agent", Output: "conflict: schema.go"})
	wt.observe(activity.Event{Item: activity.Item{Number: 10003, Kind: activity.Delegate, State: activity.Completed}})
	wt.observe(activity.Event{Item: activity.Item{Number: 10004, Kind: activity.Delegate, State: activity.Interrupted}})
	wt.observe(activity.Event{Item: activity.Item{Number: 10005, Kind: activity.Delegate, State: activity.Failed}})
	// Standalone merge events (from sync delegate_task) also roll up into summaryNote.
	wt.observe(activity.Event{Item: activity.Item{Number: 10012, Kind: activity.Other, State: activity.Completed}, Tool: "merge_agent", Output: "merged 1 file"})
	wt.observe(activity.Event{Item: activity.Item{Number: 10013, Kind: activity.Other, State: activity.Failed}, Tool: "merge_agent", Output: "conflict: x.go"})

	dock := strings.Join(wt.dockLines(st, 90), "\n")
	plainDock := withoutSGR(dock)
	for _, want := range []string{
		"#1 coding:internal/agent",
		"✓ merged",
		"⚠ scope",
		"#2 coding:internal/mcp",
		"✗ conflict",
		"#3 review",
		"✓ done",
		"#4 agy/gemini-4-neon",
		"⊘ stopped",
		"#5 worker-5",
		"✗ failed",
		"#6 search",
		"12s",
		"+1 more workers",
	} {
		if !strings.Contains(plainDock, want) {
			t.Errorf("dock missing %q:\n%s", want, plainDock)
		}
	}

	note := wt.summaryNote()
	for _, want := range []string{"7 workers", "3 done", "1 failed", "2 merged", "2 conflict", "1 worktree kept", "hive worktree prune"} {
		if !strings.Contains(note, want) {
			t.Errorf("summaryNote missing %q: %q", want, note)
		}
	}

	// Single worker summaryNote and plain style color fallback.
	one := newWorkerTracker(nil)
	one.observe(activity.Event{Item: activity.Item{Number: 10001, Kind: activity.Delegate, State: activity.Completed}, Input: "[coding] claude/opus · fix"})
	if one.summaryNote() != "1 worker" {
		t.Fatalf("one summaryNote = %q", one.summaryNote())
	}
	if got := workerColor(style{}, 1)("x"); got != "x" {
		t.Fatalf("plain workerColor = %q", got)
	}
	if got := formatWorkerTool(activity.Event{}); got != "Working" {
		t.Fatalf("empty formatWorkerTool = %q", got)
	}
	if got := parseWorkerLabel(""); got != "" {
		t.Fatalf("empty parseWorkerLabel = %q", got)
	}
}

func TestStepDockLineAndDeltaRendering(t *testing.T) {
	st := style{on: true}
	s1 := []activity.Step{
		{Title: "Plan", Status: activity.StepInProgress},
		{Title: "Code", Status: activity.StepPending},
		{Title: "Test", Status: activity.StepPending},
	}
	if got := formatStepDockLine(st, nil, "", 80); got != "" {
		t.Fatalf("empty dock = %q", got)
	}
	if got := withoutSGR(formatStepDockLine(st, s1, "", 80)); got != "📋 0/3 ▸ Plan" {
		t.Fatalf("dock s1 = %q", got)
	}
	if got := withoutSGR(formatStepDockLine(st, s1, stepDetail(12, 2), 80)); got != "📋 0/3 ▸ Plan · 2 agent(s) running · 12 call(s)" {
		t.Fatalf("dock with detail = %q", got)
	}
	if got := withoutSGR(formatStepDockLine(st, s1, stepDetail(12, 0), 45)); got != "📋 0/3 ▸ Plan" {
		t.Fatalf("narrow dock = %q", got)
	}
	s2 := []activity.Step{
		{Title: "Plan", Status: activity.StepDone},
		{Title: "Code", Status: activity.StepInProgress},
		{Title: "Test", Status: activity.StepSkipped},
	}
	var buf strings.Builder
	renderStepDelta(&buf, st, nil, s1, 80)
	if !strings.Contains(withoutSGR(buf.String()), "📋 Steps (0/3)") {
		t.Fatalf("initial delta should print full checklist:\n%s", buf.String())
	}
	buf.Reset()
	renderStepDelta(&buf, st, s1, s2, 80)
	plain := withoutSGR(buf.String())
	for _, want := range []string{"📋 (1/3) ✓ Plan", "📋 (1/3) ▸ Code", "📋 (1/3) – Test"} {
		if !strings.Contains(plain, want) {
			t.Errorf("delta missing %q:\n%s", want, plain)
		}
	}
	s3 := []activity.Step{
		{Title: "Plan", Status: activity.StepDone},
		{Title: "Code", Status: activity.StepFailed},
		{Title: "Test", Status: activity.StepDone},
	}
	buf.Reset()
	renderStepDelta(&buf, st, s2, s3, 80)
	if !strings.Contains(withoutSGR(buf.String()), "✗ Code") {
		t.Fatalf("failed delta missing:\n%s", buf.String())
	}
	allDone := []activity.Step{{Title: "Plan", Status: activity.StepDone}}
	if got := withoutSGR(formatStepDockLine(st, allDone, "", 80)); got != "📋 1/1 ✓ all steps done" {
		t.Fatalf("allDone dock = %q", got)
	}
	buf.Reset()
	renderStepDelta(&buf, st, allDone, allDone, 80)
	if !strings.Contains(withoutSGR(buf.String()), "✓ all steps done") {
		t.Fatalf("allDone delta = %q", buf.String())
	}
}

func TestBusyContextRowApprovalsNotificationsAndReloadNotice(t *testing.T) {
	c := Client{
		ANSI: true, Interactive: true,
		Branch: func(dir string) string { return "feat/tui" },
	}
	var info statusSummary
	info.observeTurn(domain.Turn{Reply: agent.Result{Usage: agent.Usage{Context: new(int64(90)), Capacity: new(int64(100))}}})
	c.lookupBranch(dialogue{dir: "/work/hive"}, &info)
	// Every redraw formats this row, so it must not run git again.
	c.Branch = func(string) string { t.Error("redraw looked up the branch"); return "" }

	// High ctx + dangerous + orch.
	row := withoutSGR(c.busyContextRow(dialogue{dir: "/work/hive", access: permissionChoice{dangerous: true}}, info, orchestratorState{enabled: true, lastRole: "orchestrator"}, 120))
	for _, want := range []string{"✦ orch:orchestrator", "hive", "⎇ feat/tui", "ctx 90%", "DANGEROUS"} {
		if !strings.Contains(row, want) {
			t.Errorf("busyContextRow missing %q in %q", want, row)
		}
	}
	// Pinned model + plan + medium ctx.
	info.observeTurn(domain.Turn{Reply: agent.Result{Usage: agent.Usage{Context: new(int64(70)), Capacity: new(int64(100))}}})
	rowPlan := withoutSGR(c.busyContextRow(dialogue{dir: "/work/hive", provider: "codex", model: "gpt-6.3-astra", access: permissionChoice{plan: true}}, info, orchestratorState{}, 120))
	if !strings.Contains(rowPlan, "codex/gpt-6.3-astra") || !strings.Contains(rowPlan, "plan") || !strings.Contains(rowPlan, "ctx 70%") {
		t.Fatalf("rowPlan = %q", rowPlan)
	}
	// Auto mode + low ctx.
	info.observeTurn(domain.Turn{Reply: agent.Result{Usage: agent.Usage{Context: new(int64(20)), Capacity: new(int64(100))}}})
	rowAuto := withoutSGR(c.busyContextRow(dialogue{dir: "/work/hive", provider: "claude", access: permissionChoice{next: policy.Auto}}, info, orchestratorState{}, 120))
	if !strings.Contains(rowAuto, "auto") || !strings.Contains(rowAuto, "ctx 20%") {
		t.Fatalf("rowAuto = %q", rowAuto)
	}

	// Delegated child approval card shows real tool and child attribution cleanly.
	var errOut strings.Builder
	cCard := Client{ANSI: true, Err: &errOut}
	cCard.approvalCard(agent.Approval{
		Action:  "delegate_task claude/claude-opus-5-6 [child-0123456789abcdef0123456789abcdef] / claude Bash",
		Details: `{"command":"go test ./..."}`,
	})
	gotCard := withoutSGR(errOut.String())
	if !strings.Contains(gotCard, "● Bash(go test ./...)  approval required · child claude/claude-opus-5-6") {
		t.Fatalf("unexpected child approval card:\n%s", gotCard)
	}

	// OSC 9 terminal notification helper.
	var osc strings.Builder
	notifyTerminal(&osc, false, "ignored")
	if osc.Len() != 0 {
		t.Fatal("disabled notify should write nothing")
	}
	notifyTerminal(&osc, true, "hive: turn completed")
	if osc.String() != "\033]9;hive: turn completed\007" {
		t.Fatalf("notify = %q", osc.String())
	}

	// ReloadNotice banner printed on startup.
	var out, logs strings.Builder
	cReload := Client{ANSI: true, ReloadNotice: true, Out: &out, Err: &logs}
	if err := cReload.repl(t.Context(), launch{dir: testProject}, answers(t, "/exit")); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(withoutSGR(logs.String()), "↻ Reloaded updated hive binary") {
		t.Fatalf("expected reload notice in logs:\n%s", logs.String())
	}
}

func TestLiveBusyComposerWithWorkersStepsFallbackAndNotification(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var in, out, logs lockedBuffer
		now := time.Unix(1000, 0)
		raw := false
		c := Client{
			Out: &out, Err: &logs, ANSI: true, Interactive: true,
			now:    func() time.Time { return now },
			Branch: func(string) string { return "main" },
			HasInput: func() bool {
				return in.String() != ""
			},
			Raw: func() (func(), error) {
				raw = true
				return func() { raw = false }, nil
			},
		}
		c.API = fakeAPI(func(_ context.Context, q host.Request, h host.Events) (host.Response, error) {
			if q.Op != host.Send {
				return host.Response{}, nil
			}
			h.Started(q.Submit.ThreadID(), q.Submit.Key)
			h.Activity(activity.Event{
				Item:   activity.Item{Number: 9999, Kind: activity.Other, State: activity.Running},
				Tool:   "update_steps",
				Delta:  true,
				Output: activity.EncodeSteps([]activity.Step{{Title: "Parallel work", Status: activity.StepInProgress}, {Title: "Verify", Status: activity.StepPending}}),
			})
			h.Activity(activity.Event{Item: activity.Item{Number: 10001, Kind: activity.Delegate, State: activity.Running}, Input: "[coding:internal/a] agy/gemini-4-neon · task A"})
			h.Activity(activity.Event{Item: activity.Item{Number: 10002, Kind: activity.Delegate, State: activity.Running}, Input: "[coding:internal/b] claude/claude-opus-5-6 · task B"})
			// Parallel child thinking folds into dock rather than flooding scrollback.
			h.Activity(activity.Event{Parent: 10001, Agent: "agy/gemini-4-neon", Tool: "thinking", Delta: true, Output: "folded parallel thought"})
			// Quota fallback notice.
			h.Activity(activity.Event{Item: activity.Item{Number: 10001, Kind: activity.Delegate, State: activity.Running}, Tool: "delegate_fallback", Delta: true, Output: "agy/gemini-4-neon -> claude/claude-opus-5-6"})
			time.Sleep(busyPollInterval * 3)
			synctest.Wait()

			h.Activity(activity.Event{Item: activity.Item{Number: 10001, Kind: activity.Delegate, State: activity.Completed}, Input: "[coding:internal/a] claude/claude-opus-5-6 · task A", Output: "+2 files"})
			h.Activity(activity.Event{Parent: 10001, Item: activity.Item{Number: 10003, Kind: activity.Other, State: activity.Completed}, Tool: "merge_agent", Input: "child-1", Output: "merged 2 files · cleaned"})
			h.Activity(activity.Event{Item: activity.Item{Number: 10002, Kind: activity.Delegate, State: activity.Completed}, Input: "[coding:internal/b] claude/claude-opus-5-6 · task B", Output: "+1 file · out of scope: go.mod"})
			h.Activity(activity.Event{
				Item:   activity.Item{Number: 9999, Kind: activity.Other, State: activity.Running},
				Tool:   "update_steps",
				Delta:  true,
				Output: activity.EncodeSteps([]activity.Step{{Title: "Parallel work", Status: activity.StepDone}, {Title: "Verify", Status: activity.StepDone}}),
			})
			now = now.Add(20 * time.Second)
			return answerFor(q, domain.Turn{Status: domain.Completed, Reply: agent.Result{Text: "All parallel tasks done"}}), nil
		})
		if err := c.repl(t.Context(), launch{dir: testProject, prompt: "run parallel", skip: true}, lineinput.New(&in, &logs)); err != nil {
			t.Fatal(err)
		}
		if raw {
			t.Fatal("raw mode leaked")
		}
		got := withoutSGR(out.String() + logs.String())
		for _, want := range []string{
			"⎇ main",
			"📋 0/2 ▸ Parallel work",
			"#1 coding:internal/a",
			"#2 coding:internal/b",
			"Fallback: agy/gemini-4-neon -> claude/claude-opus-5-6",
			"out of scope: go.mod",
			"2 workers (1 merged · 1 worktree kept · hive worktree prune)",
			"\033]9;hive: turn completed\007",
		} {
			if !strings.Contains(got, want) {
				t.Errorf("missing %q in output:\n%s", want, got)
			}
		}
		if strings.Contains(got, "├─ 💭") {
			t.Errorf("parallel child thoughts should be folded into dock, got:\n%s", got)
		}
	})
}
