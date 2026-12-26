package terminal

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestStepChecklistRenderingAndLiveEvent(t *testing.T) {
	steps := []activity.Step{
		{Title: "Audit repository", Status: activity.StepDone},
		{Title: "Implement update_steps", Status: activity.StepInProgress},
		{Title: "Add tests", Status: activity.StepPending},
		{Title: "Optional cleanup", Status: activity.StepSkipped},
		{Title: "Broken step", Status: activity.StepFailed},
	}

	// Styled and plain rendering.
	var styled, plain strings.Builder
	renderStepChecklist(&styled, style{on: true}, steps, 80)
	renderStepChecklist(&plain, style{}, steps, 80)
	renderStepChecklist(&plain, style{}, nil, 80)
	gotStyled := withoutSGR(styled.String())
	for _, want := range []string{"📋 Steps (1/5)", "✓ Audit repository", "▸ Implement update_steps", "○ Add tests", "– Optional cleanup", "✗ Broken step"} {
		if !strings.Contains(gotStyled, want) {
			t.Errorf("missing %q in:\n%s", want, gotStyled)
		}
	}
	if !strings.Contains(plain.String(), "Steps (1/5)\n") {
		t.Fatalf("plain checklist unexpected:\n%s", plain.String())
	}

	// Live update_steps activity event streams through call() and updates stepTracker.
	tracker := &stepTracker{}
	api := fakeAPI(func(_ context.Context, q host.Request, h host.Events) (host.Response, error) {
		h.Thinking("Planning steps")
		h.Activity(activity.Event{
			Item:   activity.Item{Number: 9999, Kind: activity.Other, State: activity.Running},
			Tool:   "update_steps",
			Delta:  true,
			Output: activity.EncodeSteps(steps),
		})
		// All-done update exercises the active == "" branch.
		h.Activity(activity.Event{
			Item:   activity.Item{Number: 9999, Kind: activity.Other, State: activity.Running},
			Tool:   "update_steps",
			Delta:  true,
			Output: activity.EncodeSteps([]activity.Step{{Title: "Done", Status: activity.StepDone}}),
		})
		h.Text("All set.")
		turn := displayedTurn()
		turn.At.Thread = q.Submit.ThreadID()
		turn.Key = q.Submit.Key
		turn.At.Target.Provider = "codex"
		turn.Reply = agent.Result{Text: "All set."}
		return host.Response{Outcome: &usecase.Outcome{Turn: turn}}, nil
	})
	var out, logs strings.Builder
	c := Client{API: api, ANSI: true, Interactive: true, Activity: "all", Out: &out, Err: &logs, OnSteps: tracker.set}
	q := host.Request{Op: host.Send, Submit: usecase.Submit{Thread: "t1", Key: "k1", Provider: "codex", Text: "go"}}
	if _, err := c.call(t.Context(), q, false, nil); err != nil {
		t.Fatal(err)
	}
	if len(tracker.snapshot()) != 1 || !strings.Contains(withoutSGR(logs.String()), "📋 Steps (1/5)") {
		t.Fatalf("expected live checklist in logs:\n%s", withoutSGR(logs.String()))
	}

	// /steps command shows active checklist and handles empty state after clear.
	var cmdOut strings.Builder
	c.Out = &cmdOut
	c.handleSteps(tracker)
	if !strings.Contains(withoutSGR(cmdOut.String()), "Steps (1/1)") {
		t.Fatalf("handleSteps output:\n%s", withoutSGR(cmdOut.String()))
	}
	tracker.clear()
	cmdOut.Reset()
	c.handleSteps(tracker)
	if !strings.Contains(withoutSGR(cmdOut.String()), "No active steps") {
		t.Fatalf("empty handleSteps output:\n%s", withoutSGR(cmdOut.String()))
	}
}

func TestPersistentGuardianCLIREPLAndApprovals(t *testing.T) {
	// --persistent launch flag parses cleanly.
	l, err := parseLaunch(fixtureProjects{}, []string{"--persistent", "-p", "hi"})
	if err != nil || !l.persistent {
		t.Fatalf("--persistent parseLaunch got (%+v, %v)", l, err)
	}

	// Direct handler + approval decision paths (allow, deny via rule, escalate).
	var out, errBuf strings.Builder
	c := Client{Out: &out, Err: &errBuf, ANSI: true}
	pg := newPersistentGuardian(false)
	defer pg.close()

	// Disabled guardian passes through unhandled.
	if _, handled, _ := c.evaluatePersistentApproval(t.Context(), pg, "t1", agent.Approval{Action: "Read"}); handled {
		t.Fatal("disabled guardian should not handle approval")
	}
	c.handlePersistent(pg, "status")
	if !strings.Contains(withoutSGR(out.String()), "not initialized") {
		t.Fatalf("uninitialized status:\n%s", out.String())
	}

	// Toggle on, record rule, check status, invalid args.
	out.Reset()
	c.handlePersistent(pg, "")
	if !pg.enabled {
		t.Fatal("expected persistent enabled")
	}
	c.handlePersistent(pg, "rule never push to origin")
	c.handlePersistent(pg, "rule ")
	c.handlePersistent(pg, "badarg")
	if !strings.Contains(errBuf.String(), "/persistent rule") || !strings.Contains(errBuf.String(), "/persistent [on|off|status|rule") {
		t.Fatalf("expected usage errors:\n%s", errBuf.String())
	}
	pg.recordUserPrompt("Please inspect files, do not delete anything")

	// Safe read-only action -> auto-allowed.
	dec, handled, _ := c.evaluatePersistentApproval(t.Context(), pg, "t1", agent.Approval{Action: "Read", Details: `{"file_path":"README.md"}`})
	if !handled || !dec.Allow {
		t.Fatalf("expected allow for Read, got (%+v, %v)", dec, handled)
	}
	// Action violating recorded policy rule -> auto-denied.
	dec, handled, _ = c.evaluatePersistentApproval(t.Context(), pg, "t1", agent.Approval{Action: "Bash", Details: `{"command":"git push origin main"}`})
	if !handled || dec.Allow || !strings.Contains(dec.Message, "Guardian denied") {
		t.Fatalf("expected deny for git push, got (%+v, %v)", dec, handled)
	}
	// High-risk unknown destructive action -> escalated to user (handled=false).
	if _, handled, _ := c.evaluatePersistentApproval(t.Context(), pg, "t1", agent.Approval{Action: "Bash", Details: `{"command":"chmod -R 777 /tmp/x"}`}); handled {
		t.Fatal("expected high-risk ambiguous command to escalate")
	}

	out.Reset()
	c.handlePersistent(pg, "status")
	gotStatus := withoutSGR(out.String())
	if !strings.Contains(gotStatus, "context=warm") || !strings.Contains(gotStatus, "reviews=3") {
		t.Fatalf("unexpected status:\n%s", gotStatus)
	}
	c.handlePersistent(pg, "off")
	if pg.enabled {
		t.Fatal("expected off")
	}
	c.handlePersistent(pg, "on")
	if !pg.enabled {
		t.Fatal("expected on")
	}
	c.handlePersistent(pg, "")
	if pg.enabled {
		t.Fatal("expected toggle off")
	}

	// Nil safety on helpers.
	var nilPG *persistentGuardian
	nilPG.close()
	nilPG.recordUserPrompt("hi")
	nilPG.addRule("no push")

	// Footer shows persistent & step progress badges.
	footer := withoutSGR(c.composerFooter(dialogue{provider: "codex", busy: "reject"}, statusSummary{persistent: true, stepsDone: 2, stepsTotal: 5}, orchestratorState{enabled: true}, 0, 140))
	if !strings.Contains(footer, "📋 2/5") || !strings.Contains(footer, "🛡 persistent") {
		t.Fatalf("expected step and persistent badges in footer:\n%s", footer)
	}
}

func TestOrchModeAndNewCommandPopupsAndREPL(t *testing.T) {
	var out, errBuf strings.Builder
	c := Client{Out: &out, Err: &errBuf, ANSI: true}
	orch := newOrchestratorState(domain.DefaultTeam(), false)
	d := dialogue{dir: "/repo", provider: "codex"}

	c.handleOrch(&orch, &d, "mode direct")
	if !orch.enabled || orch.mode != domain.OrchDirect {
		t.Fatalf("expected direct mode, got %+v", orch)
	}
	c.handleOrch(&orch, &d, "mode supervisor")
	if orch.mode != domain.OrchSupervisor {
		t.Fatalf("expected supervisor mode, got %+v", orch)
	}
	c.handleOrch(&orch, &d, "mode invalid")
	if !strings.Contains(errBuf.String(), "/orch mode supervisor|direct") {
		t.Fatalf("expected mode error, got %q", errBuf.String())
	}

	// Popups and Tab completion cover /orch mode, /persistent, /steps.
	if pop := c.popup(d, "/orch mode ", nil); len(pop.Items) != 2 || pop.Items[0].Label != "supervisor" || pop.Items[1].Label != "direct" {
		t.Fatalf("unexpected /orch mode popup: %+v", pop)
	}
	if pop := c.popup(d, "/persistent ", nil); len(pop.Items) != 4 {
		t.Fatalf("unexpected /persistent popup: %+v", pop)
	}
	if comp := c.complete(d, "/pers"); len(comp.Candidates) != 1 || !strings.HasPrefix(comp.Candidates[0], "/persistent") {
		t.Fatalf("unexpected /persistent completion: %+v", comp)
	}
	if comp := c.complete(d, "/ste"); len(comp.Candidates) < 2 {
		t.Fatalf("expected /steer and /steps candidates: %+v", comp)
	}

	// REPL end-to-end with --persistent, /steps, /persistent status, and Guardian auto-allow on Confirm.
	api := fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
		if q.Op == host.Send {
			if h.Confirm != nil {
				dec := h.Confirm(ctx, agent.Approval{Action: "Read", Details: `{"file_path":"go.mod"}`})
				if !dec.Allow {
					t.Errorf("expected persistent guardian to allow Read")
				}
			}
			turn := displayedTurn()
			turn.At.Thread = q.Submit.ThreadID()
			turn.Key = q.Submit.Key
			turn.At.Target.Provider = "codex"
			turn.Reply = agent.Result{Text: "checked"}
			return host.Response{Outcome: &usecase.Outcome{Turn: turn}}, nil
		}
		return host.Response{}, nil
	})
	var replOut, replErr strings.Builder
	rc := Client{API: api, ANSI: true, Interactive: true, Activity: "all", Out: &replOut, Err: &replErr}
	script := "/persistent status\n/steps\ncheck go.mod\n/quit\n"
	if err := rc.repl(t.Context(), launch{dir: "/repo", provider: "codex", persistent: true}, lineinput.New(strings.NewReader(script), io.Discard)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(withoutSGR(replErr.String()), "Guardian allowed") {
		t.Fatalf("expected Guardian allowed log in stderr:\n%s", withoutSGR(replErr.String()))
	}
}

func TestPersistentRuleDoesNotEnableDisabledGuardian(t *testing.T) {
	// 1. After --no-persistent (initial disabled state), adding a rule keeps pg.enabled false
	// and preserves the rule once explicitly enabled (even across reset).
	var out, errBuf strings.Builder
	c := Client{Out: &out, Err: &errBuf, ANSI: true}
	pg := newPersistentGuardian(false)
	defer pg.close()

	c.handlePersistent(pg, "rule never push to origin")
	if pg.enabled {
		t.Fatal("adding a rule must not enable a disabled persistent guardian")
	}
	if got := withoutSGR(out.String()); !strings.Contains(got, "/persistent on") {
		t.Fatalf("expected off hint in output:\n%s", got)
	}
	req := host.Request{Op: host.Send, Submit: usecase.Submit{Text: "hello"}}
	pg.prepare(&req)
	if req.Submit.Shadow {
		t.Fatal("disabled persistent guardian must not enable Shadow after adding a rule")
	}
	if _, handled, _ := c.evaluatePersistentApproval(t.Context(), pg, "t1", agent.Approval{Action: "Bash", Details: `{"command":"git push origin main"}`}); handled {
		t.Fatal("disabled guardian must not evaluate approvals after adding a rule")
	}

	pg.reset("Keep off across reset")
	if pg.enabled {
		t.Fatal("reset must keep disabled guardian off")
	}
	c.handlePersistent(pg, "on")
	if !pg.enabled {
		t.Fatal("expected explicit /persistent on to enable guardian")
	}
	dec, handled, _ := c.evaluatePersistentApproval(t.Context(), pg, "t1", agent.Approval{Action: "Bash", Details: `{"command":"git push origin main"}`})
	if !handled || dec.Allow || !strings.Contains(dec.Message, "Guardian denied") {
		t.Fatalf("expected rule added while off to be enforced after on, got (%+v, %v)", dec, handled)
	}

	// 2. After /persistent off (both with and without reset), adding rules keeps pg.enabled false
	// and preserves both earlier and newly added rules after explicit /persistent on.
	c.handlePersistent(pg, "off")
	c.handlePersistent(pg, "rule never delete production")
	if pg.enabled {
		t.Fatal("adding a rule after /persistent off must not re-enable guardian")
	}
	pg.reset("After off reset")
	c.handlePersistent(pg, "rule never force push")
	if pg.enabled {
		t.Fatal("adding a rule after /persistent off and reset must not re-enable guardian")
	}
	c.handlePersistent(pg, "on")
	if !pg.enabled {
		t.Fatal("expected /persistent on to enable guardian")
	}
	if got := pg.reviewer.Board().Len(); got != 3 {
		t.Fatalf("board posts = %d, want 3 (no duplicate replay)", got)
	}
	dec, handled, _ = c.evaluatePersistentApproval(t.Context(), pg, "t1", agent.Approval{Action: "Bash", Details: `{"command":"git push origin main"}`})
	if !handled || dec.Allow {
		t.Fatalf("expected original rule preserved, got (%+v, %v)", dec, handled)
	}

	// 3. REPL end-to-end with --no-persistent and /persistent off:
	// adding a rule must keep Submit.Shadow false until explicit /persistent on.
	var shadows []bool
	api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		if q.Op == host.Send {
			shadows = append(shadows, q.Submit.Shadow)
			turn := displayedTurn()
			turn.At.Thread = q.Submit.ThreadID()
			turn.Key = q.Submit.Key
			turn.At.Target.Provider = "codex"
			turn.Reply = agent.Result{Text: "ok"}
			return host.Response{Outcome: &usecase.Outcome{Turn: turn}}, nil
		}
		return host.Response{}, nil
	})
	var replOut, replErr strings.Builder
	rc := Client{API: api, ANSI: false, Interactive: true, Activity: "none", Out: &replOut, Err: &replErr}
	script := strings.Join([]string{
		"/persistent rule never push to origin",
		"first prompt while off",
		"/persistent on",
		"second prompt after on",
		"/persistent off",
		"/persistent rule never delete files",
		"third prompt after off and rule",
		"/quit",
		"",
	}, "\n")
	if err := rc.repl(t.Context(), launch{dir: "/repo", provider: "codex", noPersistent: true}, lineinput.New(strings.NewReader(script), io.Discard)); err != nil {
		t.Fatal(err)
	}
	if len(shadows) != 3 || shadows[0] || !shadows[1] || shadows[2] {
		t.Fatalf("Submit.Shadow sequence = %v, want [false true false]", shadows)
	}
}
