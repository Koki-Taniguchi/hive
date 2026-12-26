package terminal

import (
	"context"
	"errors"
	"io"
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
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestDefaultGuardianReviewsWithoutGranting(t *testing.T) {
	for _, off := range []bool{true, false} {
		var args []string
		if off {
			args = []string{"--no-persistent"}
		}
		var seen bool
		api := fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
			if q.Op != host.Send {
				return host.Response{}, nil
			}
			seen = true
			if q.Submit.Shadow == off {
				t.Errorf("shadow %t off %t", q.Submit.Shadow, off)
			}
			if h.Confirm(ctx, agent.Approval{Run: q.Submit.Key, Action: "Read", Details: "README.md"}).Allow {
				t.Error("shadow review bypassed the denial")
			}
			turn := displayedTurn()
			turn.At.Thread, turn.Key = q.Submit.ThreadID(), q.Submit.Key
			return host.Response{Outcome: &usecase.Outcome{Turn: turn}}, nil
		})
		code, out, logs := client(t, api, "/persistent status\ninspect\nno\n/exit\n", true, args...)
		if !seen || code != 0 || !strings.Contains(logs, "Approval required") || strings.Contains(logs, "Guardian suggests") == off || strings.Contains(out, "Persistent Guardian  ON") == off {
			t.Fatal(off, code, out, logs)
		}
	}
}

func TestPinnedGoalLifecycleAndLiveStepFeedback(t *testing.T) {
	var state domain.Thread
	var prompts int
	api := fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
		switch q.Op {
		case host.Status:
			return host.Response{Status: &usecase.ThreadStatus{Thread: state}}, nil
		case host.SetGoal:
			if q.Thread != state.ID || *q.Expected != state.GoalRevision {
				t.Fatal(q)
			}
			state.GoalRevision++
			state.Goal = *q.Value
		case host.Send:
			prompts++
			if prompts == 1 {
				if q.Submit.InitialGoal != "No push" || !q.Submit.Shadow || q.Submit.Text != "check" {
					t.Fatal(q)
				}
				state = domain.Thread{ID: q.Submit.ThreadID(), Goal: q.Submit.InitialGoal, GoalRevision: 1}
				for i, title := range []string{"git push", "verify"} {
					warnings := []string{"The goal rules out pushes.", "Unfinished steps disappeared."}
					h.Activity(activity.Event{Item: activity.Item{Number: 9999, Kind: activity.Other, State: activity.Running}, Tool: "update_steps", StepWarnings: warnings[i], Delta: true, Output: activity.EncodeSteps([]activity.Step{{Title: title, Status: activity.StepInProgress}})})
				}
			} else if q.Submit.InitialGoal != "" || q.Submit.Shadow {
				t.Fatal(q)
			}
			turn := displayedTurn()
			turn.At.Thread, turn.Key = q.Submit.ThreadID(), q.Submit.Key
			return host.Response{Outcome: &usecase.Outcome{Turn: turn}}, nil
		}
		return host.Response{}, nil
	})
	var out, logs strings.Builder
	c := Client{Projects: fixtureProjects{}, API: api, Interactive: true, Activity: "all", ANSI: true, Out: &out, Err: &logs}
	input := "/goal set No push\ncheck\n/goal check\n/goal set No delete\n/goal check git push\n/goal check delete files\n/goal clear\n/goal status\n/persistent off\n/goal set No push\n/clear\nnext\n/exit\n"
	if err := c.repl(t.Context(), launch{dir: "/repo", provider: "codex"}, lineinput.New(strings.NewReader(input), io.Discard)); err != nil {
		t.Fatal(err)
	}
	if prompts != 2 || state.GoalRevision != 4 {
		t.Fatal(prompts, state, out.String(), logs.String())
	}
	includes(t, withoutSGR(out.String()), "saved on first send", "Goal · No delete", "Goal cleared.", "No pinned goal", "Automatic checks are off", "No goal conflicts")
	includes(t, withoutSGR(logs.String()), "rules out pushes", "rules out deletion", "Unfinished steps disappeared")
	if strings.Count(logs.String(), "rules out pushes") != 1 {
		t.Fatal(logs.String())
	}
}

func TestGoalValidationAndFailures(t *testing.T) {
	var out, logs strings.Builder
	pg := newPersistentGuardian(true)
	defer pg.close()
	c := Client{Out: &out, Err: &logs}
	steps := &stepTracker{}
	for _, arg := range []string{"check", "???", "set", "clear extra", "set invalid\x1b", "set No push", "check"} {
		c.handleGoal(t.Context(), dialogue{}, pg, steps, arg)
	}
	includes(t, logs.String(), "Set a goal", "No pending steps", goalUsage)
	if pg.goal != "No push" {
		t.Fatal(pg.goal)
	}
	c.API = fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
		if q.Op == host.Status && q.Thread == "busy" {
			return host.Response{Status: &usecase.ThreadStatus{Thread: domain.Thread{ID: "busy", Goal: "old"}}}, nil
		}
		return host.Response{}, errors.New("failed to update")
	})
	for _, id := range []string{"stale", "busy"} {
		c.handleGoal(t.Context(), dialogue{id: id}, pg, steps, "set updated")
	}
	if pg.goal != "old" || strings.Count(logs.String(), "failed to update") != 2 {
		t.Fatal(pg, logs.String())
	}
	pg.reset("")
	pg.prepare(&host.Request{Op: host.Send, Submit: usecase.Submit{Text: "No push"}})
	if pg.reference() != "No push" {
		t.Fatal(pg)
	}
	if pop := c.popup(dialogue{}, "/usage --group-by ", nil); len(pop.Items) < 2 {
		t.Fatal(pop)
	}
}

func TestAgyQuotaAppearsWhileEditing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, w := io.Pipe()
		defer r.Close()
		defer w.Close()
		release := make(chan struct{})
		var out lockedBuffer
		api := fakeAPI(func(ctx context.Context, q host.Request, _ host.Events) (host.Response, error) {
			if q.Op == host.Usage && q.Refresh {
				if q.Provider != "agy" {
					t.Error(q)
				}
				select {
				case <-release:
				case <-ctx.Done():
					return host.Response{}, ctx.Err()
				}
				return host.Response{Usage: []usecase.Observation{{Target: policy.Target{Provider: "agy"}, LimitsAt: time.Now(), Usage: agent.Usage{Limits: []agent.Quota{{Name: "gemini-5h", UsedPercent: 100, ResetsAt: new(time.Now().Add(72 * time.Minute))}}}}}}, nil
			}
			return host.Response{}, nil
		})
		c := Client{API: api, Out: &out, Err: io.Discard, ANSI: true, AutoLimits: func(project, provider string) bool { return project == "/repo" && provider == "agy" }, Interactive: true, Raw: func() (func(), error) { return func() {}, nil }, Width: func() int { return 128 }}
		done := make(chan error, 1)
		go func() {
			done <- c.repl(t.Context(), launch{dir: "/repo", provider: "codex"}, lineinput.New(r, io.Discard))
		}()
		synctest.Wait()
		if !strings.Contains(withoutSGR(out.String()), "agy --") {
			t.Fatal(out.String())
		}
		io.WriteString(w, "/ex")
		synctest.Wait()
		out.Reset()
		close(release)
		synctest.Wait()
		if !strings.Contains(withoutSGR(out.String()), "agy 5h 0%(1h12m)") {
			t.Error(out.String())
		}
		out.Reset()
		time.Sleep(time.Minute)
		synctest.Wait()
		if !strings.Contains(withoutSGR(out.String()), "agy 5h 0%(1h11m)") {
			t.Error(out.String())
		}
		io.WriteString(w, "it\r")
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}

func TestWeeklyResetInDays(t *testing.T) {
	now := time.Unix(200, 0)
	for _, tc := range []struct {
		d    time.Duration
		want string
	}{
		{48 * time.Hour, "(in 2d00h00m)"},
		{164*time.Hour + 12*time.Minute, "(in 6d20h12m)"},
	} {
		if got := resetTime(new(now.Add(tc.d)), now); !strings.HasSuffix(got, tc.want) {
			t.Fatalf("resetTime(%v) = %q, want suffix %q", tc.d, got, tc.want)
		}
	}
}

func TestExplicitGuardianRulesSurviveConversationReset(t *testing.T) {
	pg := newPersistentGuardian(true)
	defer pg.close()
	pg.addRule("read-only")
	pg.reset("Fix tests")
	pg.disable()
	pg.reset("No push")
	pg.enable()
	c := Client{Err: io.Discard}
	dec, handled, _ := c.evaluatePersistentApproval(t.Context(), pg, "t", agent.Approval{Action: "Edit", Details: "file.go"})
	if !handled || dec.Allow || !strings.Contains(dec.Message, "Guardian denied") {
		t.Fatal(handled, dec)
	}
}

func TestAgyQuotaStartsBeforeInitialPrompt(t *testing.T) {
	started := make(chan struct{})
	api := fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
		switch {
		case q.Op == host.Usage && q.Refresh:
			close(started)
		case q.Op == host.Send:
			select {
			case <-started:
			case <-time.After(2 * time.Second):
				t.Fatal("no quota refresh before first turn")
			}
			turn := displayedTurn()
			turn.At.Thread, turn.Key = q.Submit.ThreadID(), q.Submit.Key
			return host.Response{Outcome: &usecase.Outcome{Turn: turn}}, nil
		}
		return host.Response{}, nil
	})
	c := Client{API: api, Out: io.Discard, Err: io.Discard, ANSI: true, AutoLimits: func(project, provider string) bool { return true }, Interactive: true, Raw: func() (func(), error) { return func() {}, nil }}
	if err := c.repl(t.Context(), launch{dir: "/repo", provider: "codex", prompt: "hello"}, lineinput.New(strings.NewReader("/exit\r"), io.Discard)); err != nil {
		t.Fatal(err)
	}
}

func TestPlannerNoticesAndGoalDecisions(t *testing.T) {
	var state domain.Thread
	var decisions int
	var out, logs strings.Builder
	api := fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
		switch q.Op {
		case host.Send:
			if !q.Submit.Shadow || q.Submit.SkipAutoGoal || q.Submit.InitialGoal != "" || q.Submit.InitialGoalCleared {
				t.Fatal(q)
			}
			r := completedTurn(q, testProject, "", policy.Default)
			turn := &r.Outcome.Turn
			h.Started(q.Submit.ThreadID(), q.Submit.Key)
			if state.ID == "" {
				state = domain.Thread{ID: q.Submit.ThreadID(), Goal: "Fix the parser", GoalAuto: true, GoalRevision: 1}
				h.Goal(state.Goal, "", 1)
				if !strings.Contains(logs.String(), "Automatic goal · Fix the parser") {
					t.Fatal("missing live goal", logs.String())
				}
			}
			// A live instruction may change the goal after admission.
			state.GoalProposal, state.GoalReason = q.Submit.Text, "The latest instruction changes the scope."
			state.GoalRevision++
			turn.GoalNotice, turn.GoalReason, turn.GoalRevision = state.GoalProposal, state.GoalReason, state.GoalRevision
			if decisions > 0 {
				h.Goal(turn.GoalNotice, turn.GoalReason, turn.GoalRevision)
			}
			return r, nil
		case host.Status:
			return host.Response{Status: &usecase.ThreadStatus{Thread: state}}, nil
		case host.ResolveGoal:
			if q.Thread != state.ID || *q.Expected != state.GoalRevision || *q.Accept != (decisions == 0) {
				t.Fatal(q)
			}
			if *q.Accept {
				state.Goal, state.GoalAuto = state.GoalProposal, false
			}
			state.GoalProposal, state.GoalReason = "", ""
			state.GoalRevision++
			decisions++
		}
		return host.Response{}, nil
	})
	c := Client{API: api, Activity: "none", Out: &out, Err: &logs}
	err := c.repl(t.Context(), launch{dir: testProject, provider: "codex", prompt: "Test the parser"},
		answers(t, "/goal accept", "Write a guide", "/goal reject", "/goal", "/goal accept", "/exit"))
	if err != nil || decisions != 2 || state.Goal != "Test the parser" || strings.Count(logs.String(), "Proposed goal") != 2 {
		t.Fatal(err, decisions, state, out.String(), logs.String())
	}
	includes(t, logs.String(), "/goal set <text>", "/goal clear", "Proposed goal · Test the parser", "Proposed goal · Write a guide", "Reason · The latest instruction", "/goal accept", "/goal reject", "No pending goal proposal")
	includes(t, out.String(), "Goal accepted · Test the parser", "Goal proposal rejected", "Goal · Test the parser")
}

func TestGoalDecisionsRequireTheDisplayedRevision(t *testing.T) {
	var out, logs strings.Builder
	pg := newPersistentGuardian(false)
	state := domain.Thread{ID: "a", Goal: "Review", GoalProposal: "Fix tests", GoalReason: "Scope changed", GoalRevision: 5}
	var saved *host.Request
	c := Client{Out: &out, Err: &logs, API: fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		switch q.Op {
		case host.Status:
			return host.Response{Status: &usecase.ThreadStatus{Thread: state}}, nil
		case host.ResolveGoal:
			saved = &q
			return host.Response{}, domain.ErrGoalChanged
		}
		t.Fatal(q)
		return host.Response{}, nil
	})}
	run := func(arg string) { c.handleGoal(t.Context(), dialogue{id: "a"}, pg, &stepTracker{}, arg) }
	run("accept") // first read, no prior display
	state.GoalRevision++
	run("check test") // silent refresh must not authorize a decision
	run("reject")
	state.GoalReason = "New requirement"
	run("accept")
	state.Active = "busy"
	run("accept")
	if saved != nil || pg.goal != "Review" || strings.Count(out.String(), "Proposed goal") != 3 {
		t.Fatal(saved, out.String(), logs.String())
	}
	state.Active = ""
	run("accept")
	if saved == nil || !*saved.Accept || *saved.Expected != 6 || pg.goal != "Review" {
		t.Fatal(saved, pg)
	}
	includes(t, logs.String(), "Review the current proposal", "idle", domain.ErrGoalChanged.Error())
	saved = nil
	for _, unsafe := range []string{"secret=abc123def", "hidden\x1b]0;x", "hidden\u202e", "hidden\n/goal accept", ""} {
		state.GoalReason = unsafe
		run("status")
		run("accept")
	}
	if saved != nil || strings.Contains(out.String()+logs.String(), "abc123def") || strings.Contains(out.String()+logs.String(), "hidden\x1b") || pg.shownGoal != (goalNotice{}) {
		t.Fatal("unsafe proposal was displayed or accepted", saved)
	}
	state.GoalProposal, state.GoalReason = "", ""
	state.Goal = "secret=abc123def"
	run("status")
	if strings.Contains(out.String(), "abc123def") {
		t.Fatal("unsafe goal was displayed")
	}
	state.Goal = ""
	run("status")
	pg.enable()
	defer pg.close()
	run("status")
	state.Goal, state.GoalAuto = "Review the changes", true
	run("status")
	includes(t, out.String(), "No pinned goal", "The planner can draft", "Automatic goal · Review the changes")
}

func TestGoalResumeStatusAndFork(t *testing.T) {
	state := domain.Thread{ID: "saved", Project: testProject, Goal: "Review", GoalProposal: "Add CLI tests", GoalReason: "Coverage requested", GoalRevision: 3, Target: policy.Target{Provider: "codex"}}
	api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		switch q.Op {
		case host.List:
			return host.Response{Threads: []domain.Thread{state}}, nil
		case host.Context:
			return host.Response{Timeline: &usecase.Timeline{Thread: state}}, nil
		case host.Status:
			return host.Response{Status: &usecase.ThreadStatus{Thread: state}}, nil
		case host.ResolveGoal:
			if q.Thread != "saved" || *q.Expected != 3 || *q.Accept {
				t.Fatal(q)
			}
			state.GoalProposal, state.GoalReason = "", ""
		case host.Send:
			if q.Submit.Parent != "saved" || q.Submit.InitialGoal != "" || q.Submit.InitialGoalCleared {
				t.Fatal(q)
			}
			return completedTurn(q, testProject, "", policy.Default), nil
		}
		return host.Response{}, nil
	})
	c := Client{API: api}
	var out, logs strings.Builder
	c.Out, c.Err = &out, &logs
	err := c.repl(t.Context(), launch{dir: testProject, selected: state, resume: true},
		answers(t, "/status", "/fork", "/goal accept", "different work", "/resume saved", "/goal reject", "/exit"))
	if err != nil || state.GoalProposal != "" || strings.Count(out.String(), "Proposed goal · Add CLI tests") != 3 {
		t.Fatal(err, out.String(), logs.String())
	}
	includes(t, logs.String(), "No pending goal proposal")
	includes(t, out.String(), "Coverage requested", "Goal proposal rejected")
	for _, sub := range []string{"accept", "reject"} {
		prefix := "/goal " + sub[:2]
		if got := c.complete(dialogue{}, prefix).Candidates; len(got) != 1 || got[0] != sub {
			t.Fatal(got)
		}
		if pop := c.popup(dialogue{}, prefix, nil); len(pop.Items) != 1 || !pop.Items[0].Submit {
			t.Fatal(pop)
		}
	}
}

func TestPreSendGoalClearSurvivesUntilAdmission(t *testing.T) {
	var sent, reloads int
	c := Client{Out: io.Discard, Err: io.Discard, ReloadIfUpdated: func(s ReloadState) error {
		if s.ThreadID == "" {
			reloads++
		}
		return nil
	}}
	c.API = fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		if q.Op != host.Send {
			return host.Response{}, nil
		}
		sent++
		if q.Submit.InitialGoalCleared != (sent == 1 || sent == 3) || !q.Submit.Shadow ||
			(sent == 2) != (q.Submit.Thread != "") || (sent == 3) != (q.Submit.Parent != "") || (sent == 5) != (q.Submit.InitialGoal == "New goal") {
			t.Fatal(sent, q)
		}
		return completedTurn(q, testProject, "", policy.Default), nil
	})
	err := c.repl(t.Context(), launch{dir: testProject, provider: "codex"},
		answers(t, "/goal clear", "/goal", "one", "two", "/fork", "/goal clear", "three", "/new", "four", "/new", "/goal clear", "/goal set New goal", "five", "/exit"))
	if err != nil || sent != 5 || reloads != 3 {
		t.Fatal(err, sent, reloads)
	}
}

func TestResumeTracksOnlyPlannerUpdatesForSelectedRun(t *testing.T) {
	selected, turn := selectedRun()
	turn.Shadow, turn.Status, turn.Reply = true, domain.Completed, agent.Result{}
	created := selected
	created.ApplyGoalDraft("Check CLI", "")
	pending := turn
	pending.Status = domain.Running
	pending.GoalNotice, pending.GoalRevision = created.Goal, created.GoalRevision
	completion, err := created.Finish(turn, turn.Ended)
	if err != nil {
		t.Fatal(err)
	}
	done := completion.Thread
	done.ApplyGoalDraft("Check CLI and docs", "Scope expanded")
	turn.GoalNotice, turn.GoalRevision = done.Goal, done.GoalRevision
	for _, stage := range []string{"picking", "planning", "following", "successor", "unavailable"} {
		t.Run(stage, func(t *testing.T) {
			c := Client{Out: io.Discard, Err: io.Discard, API: fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
				switch q.Op {
				case host.Context:
					if stage == "picking" {
						return host.Response{Timeline: &usecase.Timeline{Thread: done, Turns: []domain.Turn{turn}}}, nil
					}
					if stage == "planning" {
						return host.Response{Timeline: &usecase.Timeline{Thread: created}, Pending: &pending}, nil
					}
					p := pending
					p.GoalNotice, p.GoalRevision = "", 0
					return host.Response{Timeline: &usecase.Timeline{Thread: selected}, Pending: &p}, nil
				case host.Follow:
					return host.Response{Outcome: &usecase.Outcome{Turn: turn}}, nil
				case host.Status:
					if stage == "unavailable" {
						return host.Response{}, domain.ErrMissing
					}
					state := done
					if stage == "successor" {
						state.Head++
					}
					return host.Response{Status: &usecase.ThreadStatus{Thread: state}}, nil
				}
				t.Fatal(q)
				return host.Response{}, nil
			})}
			got, err := c.openSelected(t.Context(), selected)
			if stage == "unavailable" || stage == "successor" {
				if err == nil || got != (domain.Thread{}) {
					t.Fatal(got, err)
				}
			} else if err != nil || got != done {
				t.Fatal(got, err)
			}
		})
	}
	wrong := created
	wrong.Title = "New title"
	if _, err := resolveSelection(selected, host.Response{Timeline: &usecase.Timeline{Thread: wrong}, Pending: &pending}); !errors.Is(err, usecase.ErrChanged) {
		t.Fatal(err)
	}
	bad := done
	bad.Goal = "unsafe\n"
	if matchesGoalUpdate(selected, bad, turn) {
		t.Fatal("invalid initial goal accepted")
	}
	pinned := selected
	pinned.PinGoal("Manual")
	if matchesGoalUpdate(pinned, done, turn) {
		t.Fatal("an automatic update replaced the goal of the user")
	}
	proposed := pinned
	proposed.ApplyGoalDraft("Check docs", "Scope changed")
	turn.GoalNotice, turn.GoalReason, turn.GoalRevision = proposed.GoalProposal, proposed.GoalReason, proposed.GoalRevision
	if !matchesGoalUpdate(pinned, proposed, turn) {
		t.Fatal("rejected a recorded proposal")
	}
}

func TestQueuedGoalDecisionCannotAcceptALaterProposal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		in := newChanLineReader()
		var logs strings.Builder
		api := fakeAPI(func(_ context.Context, q host.Request, h host.Events) (host.Response, error) {
			if q.Op != host.Send {
				t.Fatal(q)
			}
			h.Started(q.Submit.ThreadID(), q.Submit.Key)
			in.push("/goal accept")
			time.Sleep(2 * busyPollInterval)
			synctest.Wait()
			if in.hasInput() {
				t.Fatal("goal command not queued")
			}
			h.Goal("Added docs", "Scope changed", 2)
			in.close()
			return completedTurn(q, testProject, "", policy.Default), nil
		})
		c := Client{API: api, HasInput: in.hasInput, Out: io.Discard, Err: &logs}
		if err := c.repl(t.Context(), launch{dir: testProject, provider: "codex", prompt: "Review code"}, in); err != nil {
			t.Fatal(err)
		}
		includes(t, logs.String(), "Review /goal and decide while idle.")
	})
}
