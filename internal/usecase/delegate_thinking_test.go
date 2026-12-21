package usecase

import (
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
	if h := childHooksFor(parentHooks, agent.Approval{}, 0, "agy/neon"); h.Thinking != nil || h.Activity != nil {
		t.Fatal("expected nil relay when parentNum == 0")
	}

	// No thinking relay when Details == false.
	noDetails := parentHooks
	noDetails.Details = false
	if h := childHooksFor(noDetails, agent.Approval{}, 10001, "agy/neon"); h.Thinking != nil || h.Activity == nil {
		t.Fatal("expected nil Thinking when Details == false")
	}

	// With Details == true and parentNum > 0, subagent Thinking streams as transient delta events.
	h := childHooksFor(parentHooks, agent.Approval{}, 10001, "agy/gemini-4-neon")
	if h.Thinking == nil {
		t.Fatal("expected Thinking relay")
	}

	// Empty delta and short partial delta without newline do not emit yet.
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

	// Duplicate line is deduplicated.
	h.Thinking("Inspecting ## file main.go\n")
	if len(events) != 1 {
		t.Fatalf("expected duplicate to be suppressed, got %d", len(events))
	}

	// Blank-only lines produce nothing.
	h.Thinking("   \n## \n")
	if len(events) != 1 {
		t.Fatalf("expected blank lines to be ignored, got %d", len(events))
	}

	// Long single-line delta (> 120 bytes without newline) flushes immediately.
	h.Thinking(strings.Repeat("checking ", 20))
	if len(events) != 2 || !strings.HasPrefix(events[1].Output, "checking") {
		t.Fatalf("expected long delta flush, got %+v", events)
	}

	// Oversized multi-byte UTF-8 buffer trims cleanly on a rune boundary.
	h.Thinking(strings.Repeat("日本語思考中", 200))
	if len(events) != 3 || !utf8.ValidString(events[2].Output) {
		t.Fatalf("expected valid UTF-8 output after trim, got %+v", events)
	}
}
