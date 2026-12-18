package agent

import (
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/testprop"
)

func TestFeedbackCannotApproveOrCrossBoundariesProperty(t *testing.T) {
	a := Approval{Run: "current", Feedback: true}
	for _, bad := range []string{strings.Repeat("a", 4097), "x\n", "x\r", "x\x00", "\xff", "  "} {
		if v := a.Check(Decision{Message: bad}); v != (Decision{}) {
			t.Fatal(v)
		}
	}
	for _, reason := range []string{"yes", "他の方法で", strings.Repeat("a", 4096)} {
		h := Hooks{Confirm: func(Approval) Decision { return Decision{Message: reason} }}
		if v := h.Review(a); v.Allow || v.Message != reason {
			t.Fatal(v)
		}
		if v := h.Review(Approval{}); v != (Decision{}) {
			t.Fatal(v)
		}
	}
	p := func(s string, granted, feedback bool) bool {
		input := Decision{Message: s, Allow: granted}
		out := (Approval{Feedback: feedback}).Check(input)
		return out.Allow == (granted && s == "") && (out.Message == "" || feedback && !granted && out.Message == s)
	}
	testprop.Config{Cases: 100}.Check(t, p)
}
