package agent

import (
	"context"
	"slices"
	"testing"
)

func TestInteractionScopeChecksBeforeContactingClient(t *testing.T) {
	for _, tc := range []struct {
		name, key                  string
		cancel, plan, ask, confirm bool
	}{
		{"active", "r", false, false, true, true},
		{"planning", "r", false, true, true, false},
		{"different-run", "other", false, false, false, false},
		{"canceled", "r", true, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			var asked, confirmed int
			client := Hooks{
				Started: func(string, string) { t.Fatal("driver started a second run") },
				Goal:    func(string, string, uint64) { t.Fatal("driver proposed a goal") },
				Input:   func(q Question) []string { asked++; return []string{"Two"} },
				Confirm: func(a Approval) Decision { confirmed++; return Decision{Allow: true} },
			}
			bound := client.ForTurn(ctx, tc.key, tc.plan)
			if bound.Started != nil || client.Started == nil || bound.Goal != nil || client.Goal == nil || (bound.Confirm == nil) != tc.plan {
				t.Fatal("wrong hook visibility")
			}
			if tc.cancel {
				stop()
			}
			ans := bound.Input(singleChoice())
			allowed := bound.Ask("r", "edit", "source")
			if tc.ask != slices.Equal(ans, []string{"Two"}) || tc.ask != (asked == 1) || tc.confirm != allowed || tc.confirm != (confirmed == 1) {
				t.Fatal(ans, allowed, asked, confirmed)
			}
		})
	}
}

func TestInteractionCancellationWhileWaitingDiscardsResponse(t *testing.T) {
	for _, reply := range []Decision{{Allow: true}, {Message: "feedback"}} {
		ctx, cancel := context.WithCancel(t.Context())
		called := false
		h := Hooks{Confirm: func(Approval) Decision { called = true; cancel(); return reply }}.ForTurn(ctx, "r", false)
		if got := h.Confirm(Approval{Run: "r", Feedback: true}); !called || got != (Decision{}) {
			t.Fatal(reply, got)
		}
		cancel()
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	called := false
	h := Hooks{Input: func(Question) []string { called = true; cancel(); return []string{"Two"} }}.ForTurn(ctx, "r", false)
	if got := h.Input(singleChoice()); !called || got != nil {
		t.Fatal(got)
	}
}

func TestInteractionRequiresNonemptyRun(t *testing.T) {
	client := Hooks{Confirm: func(Approval) Decision { t.Fatal("unnamed run asked for permission"); return Decision{} }}
	if client.ForTurn(t.Context(), "", false).Ask("", "edit", "source") {
		t.Fatal("unnamed grant")
	}
}

func TestInteractionValidationAppliesToDirectCallbacks(t *testing.T) {
	a := Approval{Run: "r", Feedback: true}
	empty := Hooks{}.ForTurn(t.Context(), "r", false)
	if empty.Input(singleChoice()) != nil || empty.Confirm(a) != (Decision{}) {
		t.Fatal("absent client answered")
	}
	calls := 0
	client := Hooks{
		Confirm: func(Approval) Decision { return Decision{Message: "skip this file"} },
		Input:   func(Question) []string { calls++; return []string{"unexpected"} },
	}.ForTurn(t.Context(), "r", false)
	if v := client.Confirm(a); v != (Decision{Message: "skip this file"}) {
		t.Fatal(v)
	}
	a.Feedback = false
	if v := client.Confirm(a); v != (Decision{}) {
		t.Fatal(v)
	}
	if got := client.Input(Question{Run: "r"}); got != nil || calls != 0 {
		t.Fatal(got, calls)
	}
	if got := client.Input(singleChoice()); got != nil || calls != 1 {
		t.Fatal(got, calls)
	}
}
