package usecase

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
)

type hookGate struct {
	depth int
	calls []string
}

func (g *hookGate) Lock()   { g.depth++ }
func (g *hookGate) Unlock() { g.depth-- }

func TestDelegatedIOUsesOneGatePerInteraction(t *testing.T) {
	gate := new(hookGate)
	record := func(msg string) {
		t.Helper()
		if gate.depth != 1 {
			t.Fatalf("gate depth %d in %q", gate.depth, msg)
		}
		gate.calls = append(gate.calls, msg)
	}
	h := serializeHooks(agent.Hooks{
		Input:   func(q agent.Question) []string { record(q.Text); return []string{"answer"} },
		Confirm: func(q agent.Approval) agent.Decision { record(q.Action); return agent.Decision{Allow: true} },
		Text:    record, Activity: func(e activity.Event) { record(e.Input) }, Thinking: record,
	}, gate)
	h.Think("thought")
	h.Write("text")
	h.Activity(activity.Event{Input: "tool"})
	if !h.Ask("run", "edit", "details") {
		t.Fatal("lost decision")
	}
	if got := h.Input(agent.Question{Text: "query"}); !slices.Equal(got, []string{"answer"}) {
		t.Fatal(got)
	}
	if gate.depth != 0 || !slices.Equal(gate.calls, []string{"thought", "text", "tool", "edit", "query"}) {
		t.Fatal(gate)
	}
}

func TestBindingSharesTheGateBetweenParentAndChild(t *testing.T) {
	gate := new(hookGate)
	p, th, arg := delegation()
	d := dispatch{before: th, outcome: Outcome{Turn: p}}
	h := agent.Hooks{
		Text: func(msg string) {
			if gate.depth != 1 {
				t.Errorf("unlocked output %s", msg)
			}
			gate.calls = append(gate.calls, msg)
		},
		Confirm: func(a agent.Approval) agent.Decision {
			if gate.depth != 1 || a.Run != p.Key {
				t.Errorf("unlocked or unrelated approval %+v", a)
			}
			gate.calls = append(gate.calls, a.Run)
			return agent.Decision{}
		},
	}
	parent := new(Service).bindDelegation(t.Context(), &d, h, gate)
	parent.Write("parent")
	if d.request.Delegate == nil {
		t.Fatal("missing delegate")
	}
	if _, err := (*d.request.Delegate)(t.Context(), arg); !errors.Is(err, ErrToolDenied) {
		t.Fatal(err)
	}
	if gate.depth != 0 || !slices.Equal(gate.calls, []string{"parent", p.Key}) {
		t.Fatal(gate)
	}
}

func TestToolResultsPointOutAStaleStepList(t *testing.T) {
	p, th, _ := delegation()
	d := dispatch{before: th, outcome: Outcome{Turn: p}}
	h := new(Service).bindDelegation(t.Context(), &d, agent.Hooks{Activity: func(activity.Event) {}}, new(hookGate))
	call := func(a agent.ToolInput) string {
		t.Helper()
		c, err := (*d.request.Delegate)(t.Context(), a)
		if err != nil {
			t.Fatal(err)
		}
		return c.Notice
	}
	wait := agent.ToolInput{Op: "wait"}
	running := activity.Event{Item: activity.Item{Kind: activity.Command, State: activity.Running}}
	for range staleStepCalls - 1 {
		h.Activity(running)
	}
	for _, e := range []activity.Event{
		{Item: activity.Item{Kind: activity.Command, State: activity.Completed}},
		{Item: activity.Item{Kind: activity.Delegate, State: activity.Running}},
		{Item: running.Item, Parent: 1}, {Item: running.Item, Delta: true},
	} {
		h.Activity(e)
	}
	if got := call(wait); got != "" {
		t.Fatal(got)
	}
	h.Activity(running)
	if got := call(wait); !strings.Contains(got, "25 tool calls old") {
		t.Fatal(got)
	}
	call(agent.ToolInput{Op: "steps", Steps: []activity.Step{{Title: "Test", Status: activity.StepInProgress}}})
	if got := call(wait); got != "" {
		t.Fatal(got)
	}
}

func TestSerializeHooksPreservesMissingCallbacks(t *testing.T) {
	h := serializeHooks(agent.Hooks{}, new(hookGate))
	if h.Input != nil || h.Confirm != nil || h.Text != nil || h.Activity != nil {
		t.Fatal("callback installed without a recipient")
	}
}

func TestChildInteractionsAreLabeledWithTheirParentAndAction(t *testing.T) {
	parent := agent.Hooks{
		Confirm: func(q agent.Approval) agent.Decision {
			if q.Run != "parent" || q.Action != "task / edit" || q.Details != "file" {
				t.Fatal(q)
			}
			return agent.Decision{Allow: true}
		},
		Input: func(q agent.Question) []string {
			if q.Run != "parent" || q.Origin != "task / question" || q.Text != "details?" {
				t.Fatal(q)
			}
			return []string{"yes"}
		},
	}
	h := childHooks(parent, agent.Approval{Run: "parent", Action: "task"})
	if !h.Ask("child", "edit", "file") {
		t.Fatal("missing approval")
	}
	q := agent.Question{Run: "child", Origin: "question", Text: "details?", Freeform: true}
	if got := h.Answer(q); !slices.Equal(got, []string{"yes"}) {
		t.Fatal(got)
	}
}
