package agent

import (
	"strings"
	"testing"
)

func TestInputAndHooks(t *testing.T) {
	r := Request{Key: "k", Prompt: "current"}
	if r.Text() != r.Prompt {
		t.Fatal(r.Text())
	}
	r.Context = `{"history":"old"}`
	want := ContextLabel + r.Context + "\n\nCurrent user message:\ncurrent"
	if r.Text() != want {
		t.Fatal(r.Text())
	}
	var h Hooks
	if h.Ask("k", "tool", "run") {
		t.Fatal("missing approval client")
	}
	h.Write("no client")
	h.Think("no client")
	var text, thought strings.Builder
	h.Text = func(s string) {
		if s == "" {
			t.Fatal("empty chunk")
		}
		text.WriteString(s)
	}
	h.Thinking = func(s string) {
		thought.WriteString(s)
	}
	h.Write("")
	h.Write("one")
	h.Write("two")
	h.Think("")
	h.Think("plan")
	h.Narrate(" then note") // no listener of its own
	var note string
	h.Narration = func(s string) { note += s }
	h.Narrate("")
	h.Narrate("next")
	h.Confirm = func(a Approval) Decision {
		return Decision{Allow: a == (Approval{Run: "k", Action: "tool", Details: "run"})}
	}
	if !h.Ask("k", "tool", "run") || h.Ask("other", "tool", "run") || text.String() != "onetwo" || thought.String() != "plan then note" || note != "next" {
		t.Fatal("hook payload mismatch")
	}
}

func TestFinalOffset(t *testing.T) {
	for _, n := range []int{-2, 0, 1, 2, 3, 4, 5, 6, 7} {
		r := Result{Text: "前後", FinalOffset: n}
		want := r.Text
		if n == 3 {
			want = "後"
		}
		if r.FinalText() != want || r.Text != "前後" {
			t.Fatal(r)
		}
	}
}

func TestFinalAnswerStartsAfterASingleByte(t *testing.T) {
	if got := (Result{Text: "\n結論", FinalOffset: 1}).FinalText(); got != "結論" {
		t.Fatal(got)
	}
}
