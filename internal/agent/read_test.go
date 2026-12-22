package agent

import (
	"math"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/activity"
)

func TestThreadReadModesAreExclusive(t *testing.T) {
	for _, a := range []ToolInput{{}, {Offset: math.MaxInt}, {Request: "q", Role: "user"}, {Request: "r", Role: "assistant", ByteOffset: 1}} {
		if !a.ValidRead() {
			t.Fatal(a)
		}
	}
	for _, a := range []ToolInput{{Role: "user"}, {ByteOffset: 1}, {Offset: -1}, {Request: "q"}, {Request: "q", Role: "system"}, {Request: "r", Role: "assistant", ByteOffset: -1}, {Offset: 1, Request: "q", Role: "user"}} {
		if a.ValidRead() {
			t.Fatal(a)
		}
	}
}

func TestValidSteps(t *testing.T) {
	if !(ToolInput{Steps: []activity.Step{{Title: "Plan", Status: activity.StepInProgress}}}).ValidSteps() {
		t.Fatal("expected valid steps")
	}
	for _, a := range []ToolInput{
		{},
		{Steps: []activity.Step{}},
		{Steps: []activity.Step{{Title: " ", Status: activity.StepPending}}},
		{Steps: []activity.Step{{Title: "Plan", Status: "invalid"}}},
	} {
		if a.ValidSteps() {
			t.Fatalf("expected invalid steps: %+v", a)
		}
	}
}

func TestValidReplaces(t *testing.T) {
	sixteen := make([]string, 16)
	for i := range sixteen {
		sixteen[i] = string(rune('a' + i))
	}
	for _, a := range []ToolInput{
		{Name: "topic", Replaces: []string{"old"}},
		{Name: "topic", Replaces: sixteen},
	} {
		if !a.ValidReplaces() {
			t.Fatalf("expected valid replaces: %+v", a)
		}
	}
	seventeen := append(append([]string(nil), sixteen...), "q")
	for _, a := range []ToolInput{
		{Name: "topic"},
		{Name: "topic", Replaces: []string{}},
		{Name: "topic", Replaces: []string{""}},
		{Name: "topic", Replaces: []string{"  "}},
		{Name: "topic", Replaces: []string{"topic"}},
		{Name: "topic", Replaces: []string{"old", "old"}},
		{Name: "topic", Replaces: seventeen},
	} {
		if a.ValidReplaces() {
			t.Fatalf("expected invalid replaces: %+v", a)
		}
	}
}
