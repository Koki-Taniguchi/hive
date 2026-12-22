package usecase_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestUpdateStepsToolValidationAndNonDelegatingTurn(t *testing.T) {
	ctx := t.Context()
	s, grant := toolService(t, policy.Tools{Enabled: true})

	// Invalid inputs are rejected with ErrToolDenied.
	for _, bad := range []agent.ToolInput{
		{},
		{Steps: []activity.Step{}},
		{Steps: []activity.Step{{Title: "  ", Status: activity.StepPending}}},
		{Steps: []activity.Step{{Title: "step", Status: "unknown"}}},
	} {
		if _, err := s.CallTool(ctx, grant, "update_steps", bad); !errors.Is(err, usecase.ErrToolDenied) {
			t.Fatalf("expected ErrToolDenied for %+v, got %v", bad, err)
		}
	}

	steps := []activity.Step{
		{Title: "  Inspect code  ", Status: activity.StepDone},
		{Title: "Implement\tfeature", Status: activity.StepInProgress},
		{Title: "Verify tests", Status: activity.StepPending},
	}
	want := map[string]any{"ok": true, "done": 1, "total": 3, "active": "Implement feature"}

	// Succeeds when s.Relay is nil.
	got, err := s.CallTool(ctx, grant, "update_steps", agent.ToolInput{Steps: steps})
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got (%+v, %v), want (%+v, nil)", got, err, want)
	}

	// Non-delegating turns (Targets == "") must not call s.Relay (mcpdir only
	// starts its file relay when d.request.Delegate is bound).
	var relayed bool
	s.Relay = func(context.Context, agent.ToolInput) (agent.Child, error) {
		relayed = true
		return agent.Child{}, nil
	}
	got, err = s.CallTool(ctx, grant, "update_steps", agent.ToolInput{Steps: steps})
	if err != nil || !reflect.DeepEqual(got, want) || relayed {
		t.Fatalf("got (%+v, %v) relayed=%v, want (%+v, nil) relayed=false", got, err, relayed, want)
	}
}

func TestUpdateStepsStreamsTransientActivityOverRelay(t *testing.T) {
	ctx, fixture := t.Context(), newStore(t)
	another := open(t, fixture, nil)
	var events []activity.Event
	var stale agent.Delegate

	steps := []activity.Step{
		{Title: "  Read specs ", Status: activity.StepDone},
		{Title: "Build tool", Status: activity.StepInProgress},
		{Title: "Run checks", Status: activity.StepPending},
	}

	s := open(t, fixture, func(run context.Context, r agent.Request, _ agent.Hooks) (agent.Result, error) {
		if r.Delegate == nil {
			t.Fatal("expected bound delegate relay")
		}
		stale = *r.Delegate
		another.Relay = stale

		// Direct invalid step payload on relay is denied.
		if _, err := stale(run, agent.ToolInput{Op: "steps"}); !errors.Is(err, usecase.ErrToolDenied) {
			t.Fatalf("expected ErrToolDenied for invalid relay steps, got %v", err)
		}

		// Valid CallTool relays and emits the transient update_steps activity event.
		res, err := another.CallTool(run, r.Grant, "update_steps", agent.ToolInput{Steps: steps})
		if err != nil {
			t.Fatalf("update_steps failed: %v", err)
		}
		wantSummary := map[string]any{"ok": true, "done": 1, "total": 3, "active": "Build tool"}
		if !reflect.DeepEqual(res, wantSummary) {
			t.Fatalf("summary = %+v, want %+v", res, wantSummary)
		}

		// Even if s.Relay returns an error, update_steps still succeeds.
		another.Relay = func(context.Context, agent.ToolInput) (agent.Child, error) {
			return agent.Child{}, errors.New("transient relay error")
		}
		res, err = another.CallTool(run, r.Grant, "update_steps", agent.ToolInput{
			Steps: []activity.Step{{Title: "All done", Status: activity.StepDone}},
		})
		if err != nil || !reflect.DeepEqual(res, map[string]any{"ok": true, "done": 1, "total": 1, "active": ""}) {
			t.Fatalf("res = (%+v, %v)", res, err)
		}
		return agent.Result{Text: "done"}, nil
	})

	in := first("root")
	in.Delegate = true
	in.DelegateTargets = "claude/opus"
	in.Text = "track steps"

	v, err := s.Send(ctx, in, agent.Hooks{
		Activity: func(e activity.Event) {
			events = append(events, e)
		},
	})
	if err != nil || v.Turn.Status != domain.Completed {
		t.Fatalf("send = (%+v, %v)", v, err)
	}
	if len(events) != 1 {
		t.Fatalf("expected 1 activity event, got %d: %+v", len(events), events)
	}
	wantEvent := activity.Event{
		Item:   activity.Item{Number: 9999, Kind: activity.Other, State: activity.Running},
		Tool:   "update_steps",
		Delta:  true,
		Output: activity.EncodeSteps(steps),
	}
	if events[0] != wantEvent {
		t.Fatalf("event = %+v, want %+v", events[0], wantEvent)
	}

	// After the turn ends, the stale relay must reject calls and not emit events.
	if _, err := stale(ctx, agent.ToolInput{Op: "steps", Steps: steps}); !errors.Is(err, usecase.ErrToolDenied) {
		t.Fatalf("expected ErrToolDenied on stale relay, got %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("stale relay emitted unexpected event: %+v", events)
	}

	// Relay with nil h.Activity succeeds without panicking.
	in2 := first("no-hook")
	in2.Delegate = true
	in2.DelegateTargets = "claude/opus"
	in2.Text = "track steps without hook"
	s2 := open(t, newStore(t), func(run context.Context, r agent.Request, _ agent.Hooks) (agent.Result, error) {
		got, err := (*r.Delegate)(run, agent.ToolInput{Op: "steps", Steps: steps})
		if err != nil || got.Status != "ok" {
			t.Fatalf("nil activity relay = (%+v, %v)", got, err)
		}
		return agent.Result{Text: "done"}, nil
	})
	if v2, err := s2.Send(ctx, in2, agent.Hooks{}); err != nil || v2.Turn.Status != domain.Completed {
		t.Fatalf("send2 = (%+v, %v)", v2, err)
	}
}

func TestShadowStepsWarnAboutAbandonedWorkAndPinnedConstraints(t *testing.T) {
	fixture := newStore(t)
	another := open(t, fixture, nil)
	s := open(t, fixture, func(run context.Context, r agent.Request, _ agent.Hooks) (agent.Result, error) {
		another.Relay = *r.Delegate
		for i, title := range []string{"Review", "git push", "git push"} {
			res, err := another.CallTool(run, r.Grant, "update_steps", agent.ToolInput{
				Steps: []activity.Step{{Title: title, Status: activity.StepInProgress}},
			})
			if err != nil {
				t.Fatal(err)
			}
			result := res.(map[string]any)
			if (result["plan_warning"] != nil) != (i == 1) || (result["warnings"] != nil) != (i != 0) {
				t.Fatalf("update %d = %+v", i, result)
			}
		}
		return agent.Result{Text: "done"}, nil
	})
	in := first("root")
	in.Delegate, in.DelegateTargets = true, "claude/opus"
	in.Shadow, in.InitialGoal = true, "No push"
	send(t, s, in)
}

func TestShadowMCPStreamsStepsWithoutDelegation(t *testing.T) {
	fixture := newStore(t)
	another := open(t, fixture, nil)
	s := open(t, fixture, func(ctx context.Context, r agent.Request, _ agent.Hooks) (agent.Result, error) {
		if r.Delegate == nil {
			t.Fatal("missing checklist relay")
		}
		another.Relay = *r.Delegate
		for _, op := range []string{"", "spawn", "wait", "merge"} {
			if _, err := another.Relay(ctx, agent.ToolInput{Op: op}); !errors.Is(err, usecase.ErrToolDenied) {
				t.Fatalf("op %q: %v", op, err)
			}
		}
		for i, title := range []string{"Review", "git push"} {
			got, err := another.CallTool(ctx, r.Grant, "update_steps", agent.ToolInput{Steps: []activity.Step{{Title: title, Status: activity.StepInProgress}}})
			if err != nil || (got.(map[string]any)["plan_warning"] != nil) != (i == 1) {
				t.Fatal(got, err)
			}
		}
		return agent.Result{Text: "done"}, nil
	})
	in := first("root")
	in.Shadow, in.MCP, in.InitialGoal = true, true, "No push"
	var events []activity.Event
	v, err := s.Send(t.Context(), in, agent.Hooks{Activity: func(e activity.Event) { events = append(events, e) }})
	if err != nil || v.Turn.At.Tools.Targets != "" || len(events) != 2 || events[0].StepWarnings != "" || !strings.Contains(events[1].StepWarnings, "rules out pushes") || !strings.Contains(events[1].StepWarnings, "Unfinished steps disappeared") {
		t.Fatal(err, v.Turn.At.Tools, events)
	}
}
