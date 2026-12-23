package usecase

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
)

func TestChildHooksForRelaysThinkingOnlyWithDetailsAndParent(t *testing.T) {
	var events []activity.Event
	parentHooks := agent.Hooks{
		Details:  true,
		Activity: func(e activity.Event) { events = append(events, e) },
	}

	// No thinking relay when parentNum == 0.
	if h := childHooksFor(parentHooks, agent.Approval{}, 0, "agy/neon"); h.Thinking != nil || h.Activity != nil || h.Text != nil {
		t.Fatal("expected nil relay when parentNum == 0")
	}

	// No thinking relay when Details == false.
	noDetails := parentHooks
	noDetails.Details = false
	if h := childHooksFor(noDetails, agent.Approval{}, 10001, "agy/neon"); h.Thinking != nil || h.Text != nil || h.Activity == nil {
		t.Fatal("expected nil Thinking and Text when Details == false")
	}

	// With Details == true and parentNum > 0, subagent Thinking streams every
	// completed line in full, in order, and flushes unterminated tails on tool/text boundaries.
	h := childHooksFor(parentHooks, agent.Approval{}, 10001, "agy/gemini-4-neon")
	if h.Thinking == nil || h.Text == nil {
		t.Fatal("expected Thinking and Text hooks")
	}

	// Empty delta and partial delta without newline do not emit yet.
	h.Thinking("")
	h.Thinking("Inspecting ")
	if len(events) != 0 {
		t.Fatalf("unexpected early emit: %+v", events)
	}

	// Completing the line emits a normalized event.
	h.Thinking("## **file** `main.go`\n")
	if len(events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(events))
	}
	e := events[0]
	if e.Parent != 10001 || e.Tool != "thinking" || !e.Delta || e.Agent != "agy/gemini-4-neon" || e.Output != "Inspecting ## file main.go" {
		t.Fatalf("unexpected event: %+v", e)
	}

	// Consecutive duplicate line is suppressed.
	h.Thinking("Inspecting ## file main.go\n")
	if len(events) != 1 {
		t.Fatalf("expected duplicate to be suppressed, got %d", len(events))
	}

	// Blank-only lines produce nothing.
	h.Thinking("   \n## \n")
	if len(events) != 1 {
		t.Fatalf("expected blank lines to be ignored, got %d", len(events))
	}

	// Multiple completed lines in one chunk are all relayed in order, in full (not cut to 160 bytes).
	longLine := "Analyzing " + strings.Repeat("detail ", 40) + "end"
	h.Thinking("## First step\n" + longLine + "\nThird step\npartial tail")
	if len(events) != 4 {
		t.Fatalf("expected 4 events, got %d: %+v", len(events), events)
	}
	if events[1].Output != "First step" || events[2].Output != longLine || events[3].Output != "Third step" {
		t.Fatalf("unexpected multi-line outputs: %q, %q, %q", events[1].Output, events[2].Output, events[3].Output)
	}

	// Delta activity events do not flush the unterminated tail, while starting a tool does.
	h.Activity(activity.Event{Item: activity.Item{Number: 1, Kind: activity.Command, State: activity.Running}, Delta: true, Output: "out"})
	if len(events) != 4 {
		t.Fatalf("delta activity flushed tail prematurely: %+v", events)
	}
	h.Activity(activity.Event{Item: activity.Item{Number: 1, Kind: activity.Read, State: activity.Running}})
	if len(events) != 6 || events[4].Tool != "thinking" || events[4].Output != "partial tail" || events[5].Item.Kind != activity.Read {
		t.Fatalf("expected tail flushed before tool start: %+v", events[4:])
	}

	// Unterminated tail is flushed when finishing a tool.
	h.Thinking("tail before tool end")
	h.Activity(activity.Event{Item: activity.Item{Number: 1, Kind: activity.Read, State: activity.Completed}})
	if len(events) != 8 || events[6].Tool != "thinking" || events[6].Output != "tail before tool end" || events[7].Item.State != activity.Completed {
		t.Fatalf("expected tail flushed before tool end: %+v", events[6:])
	}

	// Unterminated tail is flushed when the child writes reply text.
	h.Thinking("tail before reply")
	h.Write("Final answer")
	if len(events) != 9 || events[8].Tool != "thinking" || events[8].Output != "tail before reply" {
		t.Fatalf("expected tail flushed before reply text: %+v", events[8:])
	}
	// Flushing an already-empty buffer is a no-op.
	h.Write("more text")
	if len(events) != 9 {
		t.Fatalf("unexpected extra flush: %+v", events)
	}

	// Pending buffer is bounded at 4096 bytes and flushes cleanly on a UTF-8 rune boundary.
	before := len(events)
	h.Thinking(strings.Repeat("日本語思考中", 300)) // 5400 bytes, no newline
	if len(events) != before+1 || !utf8.ValidString(events[before].Output) || len(events[before].Output) > 4096 || len(events[before].Output) < 4090 {
		t.Fatalf("unexpected bounded flush: count=%d len=%d valid=%v", len(events)-before, len(events[before].Output), utf8.ValidString(events[before].Output))
	}
	// Remainder is flushed when the child writes text.
	h.Write("done")
	if len(events) != before+2 || !utf8.ValidString(events[before+1].Output) || len(events[before].Output)+len(events[before+1].Output) != len(strings.Repeat("日本語思考中", 300)) {
		t.Fatalf("lost bytes across bounded flush: %d + %d", len(events[before].Output), len(events[before+1].Output))
	}
}

func TestChildThoughtsKeepSignsRepeatsAndInterruptedTail(t *testing.T) {
	var got []string
	parent := agent.Hooks{Details: true, Activity: func(e activity.Event) {
		if e.Tool == "thinking" {
			got = append(got, e.Output)
		}
	}}
	h := childHooksFor(parent, agent.Approval{}, 10001, "agy/neon")
	h.Thinking("# Plan\n-1 is the limit\nsame\nsame\n")
	h.Activity(activity.Event{Item: activity.Item{Number: 1, Kind: activity.Read, State: activity.Running}})
	h.Thinking("same\nunterminated")
	flushChildThoughts(h)
	flushChildThoughts(agent.Hooks{})
	if want := []string{"Plan", "-1 is the limit", "same", "same", "unterminated"}; !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestChildProgressNotesStayApartFromReasoning(t *testing.T) {
	var got []string
	gate := new(hookGate)
	parent := serializeHooks(agent.Hooks{Details: true,
		Narration: func(string) { t.Error("child note printed as the parent's") },
		Activity: func(e activity.Event) {
			if gate.depth != 1 || e.Tool != "thinking" {
				t.Errorf("%d %+v", gate.depth, e)
			}
			got = append(got, fmt.Sprint(e.Narration, " ", e.Output))
		}}, gate)
	h := childHooksFor(parent, agent.Approval{}, 10001, "claude/opus")
	h.Think("half a line")
	h.Narrate("Reading\n\nthe **tests**.\n")
	h.Think("the tests.\n")
	if want := []string{"false half a line", "true Reading", "true the tests.", "false the tests."}; !slices.Equal(got, want) {
		t.Fatalf("%q", got)
	}
}
