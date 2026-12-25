package usecase

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
)

func TestOutputWaitsForAnAnswerWithoutBlocking(t *testing.T) {
	var calls []string
	record := func(msg string) { calls = append(calls, msg) }
	var h agent.Hooks
	// Agents that do not wait for the answer write while the question is open.
	during := func(question string) {
		record(question)
		done := make(chan struct{})
		go func() {
			defer close(done)
			h.Write(question + " text")
			h.Think(question + " thought")
			h.Narrate(question + " note")
			h.Activity(activity.Event{Input: question + " tool"})
			h.Goal(question+" goal", "", 1)
		}()
		<-done
		record(question + " answered")
	}
	h = serializeHooks(agent.Hooks{
		Input:   func(q agent.Question) []string { during(q.Text); return []string{"answer"} },
		Confirm: func(q agent.Approval) agent.Decision { during(q.Action); return agent.Decision{Allow: true} },
		Text:    record, Thinking: record, Narration: record,
		Activity: func(e activity.Event) { record(e.Input) },
		Goal:     func(notice, _ string, _ uint64) { record(notice) },
	})
	h.Write("before")
	if !h.Ask("run", "edit", "details") {
		t.Fatal("lost decision")
	}
	if got := h.Input(agent.Question{Text: "query"}); !slices.Equal(got, []string{"answer"}) {
		t.Fatal(got)
	}
	h.Write("after")
	want := []string{"before"}
	for _, q := range []string{"edit", "query"} {
		want = append(want, q, q+" answered", q+" text", q+" thought", q+" note", q+" tool", q+" goal")
	}
	if want = append(want, "after"); !slices.Equal(calls, want) {
		t.Fatalf("got  %q\nwant %q", calls, want)
	}
}

func TestOneQuestionAtATime(t *testing.T) {
	var open, most atomic.Int32
	h := serializeHooks(agent.Hooks{Confirm: func(agent.Approval) agent.Decision {
		most.Store(max(most.Load(), open.Add(1)))
		time.Sleep(time.Millisecond)
		open.Add(-1)
		return agent.Decision{Allow: true}
	}})
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			if !h.Ask("run", "edit", "") {
				t.Error("lost decision")
			}
		})
	}
	wg.Wait()
	if most.Load() != 1 {
		t.Fatalf("%d questions at once", most.Load())
	}
}

func TestBindingSharesTheGateBetweenParentAndChild(t *testing.T) {
	p, th, arg := delegation()
	d := dispatch{before: th, outcome: Outcome{Turn: p}}
	var calls []string
	var parent agent.Hooks
	parent = new(Service).bindDelegation(t.Context(), &d, serializeHooks(agent.Hooks{
		Text: func(msg string) { calls = append(calls, msg) },
		Confirm: func(a agent.Approval) agent.Decision {
			parent.Write("parent while asking")
			calls = append(calls, a.Run)
			return agent.Decision{}
		},
	}))
	parent.Write("parent")
	if d.request.Delegate == nil {
		t.Fatal("missing delegate")
	}
	if _, err := (*d.request.Delegate)(t.Context(), arg); !errors.Is(err, ErrToolDenied) {
		t.Fatal(err)
	}
	if !slices.Equal(calls, []string{"parent", p.Key, "parent while asking"}) {
		t.Fatal(calls)
	}
}

func TestToolResultsPointOutAStaleStepList(t *testing.T) {
	p, th, _ := delegation()
	d := dispatch{before: th, outcome: Outcome{Turn: p}}
	h := new(Service).bindDelegation(t.Context(), &d, agent.Hooks{Activity: func(activity.Event) {}})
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
	h := serializeHooks(agent.Hooks{})
	if h.Input != nil || h.Confirm != nil || h.Text != nil || h.Activity != nil || h.Goal != nil {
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
