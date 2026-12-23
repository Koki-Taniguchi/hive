package history

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/testprop"
)

func TestCompactionWithOlderAndNewerTurns(t *testing.T) {
	old := []Exchange{{User: "goals", Outcome: "completed"}, {User: "older", Assistant: strings.Repeat("O", 17000)}, {User: "last", Assistant: "final"}}
	extra := Exchange{User: "new", Assistant: strings.Repeat("newer", 1400)}
	for _, size := range []int{0, 16000, MaxBytes} {
		for _, tail := range []bool{false, true} {
			in := Input{Prompt: "ask", Limit: size, Turns: old, Compacted: len(old)}
			if tail {
				in.Turns = append(old, extra)
			}
			h, err := in.Prepare()
			var group struct{ Earlier, Current Snapshot }
			if err != nil || h.Omitted != 1 || h.Excerpt || json.Unmarshal([]byte(h.Context), &group) != nil || group.Earlier.First == nil || group.Earlier.First.User != "goals" || !reflect.DeepEqual(group.Earlier.Recent, old[2:]) {
				t.Fatal(h, err)
			}
			if tail {
				if !reflect.DeepEqual(group.Current.First, &extra) {
					t.Fatal("tail damaged")
				}
			} else if strings.Contains(h.Context, "current") {
				t.Fatal(h)
			}
			if next, e := in.Prepare(); e != nil || next != h {
				t.Fatal(next, e)
			}
		}
	}
	in := Input{Turns: old, Compacted: 3, Limit: MinBytes, Notes: map[string]string{"memory": strings.Repeat("x", 900)}}
	h, err := in.Prepare()
	if err != nil || h.Omitted != 3 || !strings.Contains(h.Context, "memory") || strings.Contains(h.Context, "goals") {
		t.Fatal(h, err)
	}
	in.Automatic = true
	h, err = in.Prepare()
	if err != nil || h.DeferredNotes != 1 || !strings.Contains(h.Context, "project_note_index") || !strings.Contains(h.Context, "goals") {
		t.Fatal(h, err)
	}
	in.Global = map[string]string{"global": strings.Repeat("x", 1000)}
	if v, e := in.Prepare(); !errors.Is(e, ErrBudget) || v != (Handoff{}) {
		t.Fatal(v, e)
	}
}

func TestCompactionLimitsAndFallback(t *testing.T) {
	old := Exchange{User: "begin", Assistant: strings.Repeat("x", 20000)}
	after := Exchange{User: "next", Assistant: strings.Repeat("y", 650)}
	in := Input{Turns: []Exchange{old}, Limit: 1024, Compacted: 1}
	for _, bad := range []int{-1, 2} {
		s := in
		s.Compacted = bad
		if h, e := s.Prepare(); e != ErrBoundary || h != (Handoff{}) {
			t.Fatal(h, e)
		}
	}
	for _, tc := range []struct{ limit, cap int }{{1024, 768}, {4000, 1000}, {16000, 4000}, {64000, 16000}} {
		in.Limit = tc.limit
		h, err := in.Prepare()
		var v struct{ Earlier json.RawMessage }
		if err != nil || !h.Excerpt || h.Omitted != 1 || json.Unmarshal([]byte(h.Context), &v) != nil || len(v.Earlier) != tc.cap {
			t.Fatal(err, tc, h)
		}
	}
	in.Limit = 1024
	in.Turns = append(in.Turns, after)
	h, e := in.Prepare()
	if e != nil || h.Excerpt || h.Omitted != 1 || !strings.Contains(h.Context, after.Assistant) || strings.Contains(h.Context, "begin") {
		t.Fatal(h, e)
	}
	in.Turns[1].Assistant = strings.Repeat("y", 2000)
	if v, e := in.Prepare(); e != nil || !v.Excerpt || v.Omitted != 2 || strings.Contains(v.Context, "begin") {
		t.Fatal(v, e)
	}
	in.Window = 2 * (850 + 256)
	if v, e := in.Prepare(); e != nil || !v.Excerpt || v.Omitted != 2 || len(v.Context) > 850 {
		t.Fatal(v, e)
	}
	in.Turns = in.Turns[:1]
	if v, e := in.Prepare(); e != nil || !strings.Contains(v.Context, "begin") || len(v.Context) > 850 {
		t.Fatal(v, e)
	}
}

func TestCompactionAlwaysFitsProperty(t *testing.T) {
	testprop.Config{Cases: 300}.Check(t, func(a, b uint16, n uint8, auto bool) bool {
		turns := []Exchange{{User: strings.Repeat("問", int(a)%1300)}, {User: "continue", Assistant: strings.Repeat("<&", int(b)%1000)}, {User: "new question"}}
		in := Input{Prompt: "p", Turns: turns, Limit: 1024 + int(a)%3072, Compacted: int(n) % 4, Automatic: auto, Notes: map[string]string{"note": strings.Repeat("a", int(b)%400)}, Global: map[string]string{"global": "small"}}
		got, err := in.Prepare()
		if err != nil || !json.Valid([]byte(got.Context)) || len(got.Context) > in.Limit || got.Omitted > len(turns) || got.Omitted < 0 || !strings.Contains(got.Context, "small") {
			return false
		}
		if in.Compacted == 0 {
			f := ForTurn
			if auto {
				f = ForAutomatic
			}
			expected, err := f("p", turns, in.Notes, in.Global, 0, in.Limit)
			return err == nil && got == expected
		}
		return true
	})
}

func TestCompactionCountsOmissionsInBothParts(t *testing.T) {
	huge := Exchange{User: "large", Assistant: strings.Repeat("x", 65000)}
	turns := []Exchange{{User: "goal"}, huge, {User: "earlier end"}, {User: "recent start"}, huge, huge, {User: "latest"}}
	h, err := (Input{Turns: turns, Compacted: 3, Limit: 16000}).Prepare()
	var group struct{ Earlier, Current Snapshot }
	if err != nil || json.Unmarshal([]byte(h.Context), &group) != nil {
		t.Fatal(err, h)
	}
	if h.Omitted != 3 || h.Unsummarized != 2 || group.Earlier.Omitted != 1 || group.Current.Omitted != 2 || h.Excerpt {
		t.Fatal(h)
	}
}

func TestCompactionRequiresMinimumAvailableBudget(t *testing.T) {
	for _, size := range []int{1023, 1024, 1025} {
		in := Input{Turns: []Exchange{{User: "past"}, {User: "latest"}}, Compacted: 1, Prompt: "p", Window: 2 * (size + 256 + 1)}
		h, err := in.Prepare()
		if err != nil || !strings.Contains(h.Context, "latest") || strings.Contains(h.Context, "past") != (size >= 1024) {
			t.Fatal(size, h, err)
		}
	}
}

func TestCompactionChargesBothWrappers(t *testing.T) {
	first, last := Exchange{User: "first"}, Exchange{User: "last"}
	in := Input{Turns: []Exchange{first, last}, Compacted: 1, Limit: 1024}
	minimal, err := in.Prepare()
	if err != nil {
		t.Fatal(err)
	}
	// Add a field that brings the exact serialized size to the limit.
	padding := 1024 - len(minimal.Context) - len(`,"assistant":""`)
	for _, delta := range []int{-1, 0, 1} {
		in.Turns[1].Assistant = strings.Repeat("x", padding+delta)
		h, err := in.Prepare()
		if err != nil || h.Excerpt || !strings.Contains(h.Context, in.Turns[1].Assistant) || strings.Contains(h.Context, "earlier") != (delta <= 0) || len(h.Context) > 1024 {
			t.Fatal(delta, h, err)
		}
		if delta <= 0 && len(h.Context) != 1024+delta {
			t.Fatal(delta, len(h.Context))
		}
	}
}

func TestCompactionIncludesSummaryWithinBudget(t *testing.T) {
	turns := []Exchange{{User: "first", Assistant: "done"}, {User: "latest"}}
	in := Input{Turns: turns, Compacted: 1, Limit: 4096, Summary: "Goal: ship hive. Files: a.go."}
	h, err := in.Prepare()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.Context, `"summary":"Goal: ship hive. Files: a.go."`) || len(h.Context) > 4096 {
		t.Fatalf("unexpected context with summary: %s", h.Context)
	}
	if h.Unsummarized != 0 {
		t.Fatal("a covered turn counts as unsummarized", h)
	}
	// The last section of a full summary lists the open tasks.
	in.Limit, in.Summary = 0, strings.Repeat("要", 1190)+"next: ship"
	if h, err = in.Prepare(); err != nil || !strings.Contains(h.Context, "next: ship") {
		t.Fatal(h, err)
	}
	in.Summary = strings.Repeat("要", 1400)
	if h, err = in.Prepare(); err != nil || strings.Contains(h.Context, "\ufffd") || strings.Contains(h.Context, "\\ufffd") || strings.Count(h.Context, "要") != 1333 {
		t.Fatal(h, err)
	}
}

func TestOptionalNotesOmitOversizedNotesWithoutIndex(t *testing.T) {
	big := map[string]string{"a": strings.Repeat("x", 35000), "b": strings.Repeat("y", 35000)}
	// Without OptionalNotes or Automatic, oversized notes fail with ErrBudget.
	if _, err := (Input{Prompt: "ask", Notes: big}).Prepare(); !errors.Is(err, ErrBudget) {
		t.Fatalf("explicit oversized notes: got %v, want ErrBudget", err)
	}
	// With OptionalNotes (no tools), oversized notes are omitted without emitting project_note_index.
	h, err := (Input{Prompt: "ask", Notes: big, OptionalNotes: true}).Prepare()
	if err != nil || h.Context != "" || h.DeferredNotes != 2 {
		t.Fatalf("optional oversized notes: got %+v err=%v", h, err)
	}
	// Explicit Global notes are still preserved when OptionalNotes drops project notes.
	h, err = (Input{Prompt: "ask", Notes: big, Global: map[string]string{"lang": "en"}, OptionalNotes: true}).Prepare()
	if err != nil || h.DeferredNotes != 2 || !strings.Contains(h.Context, `"global_notes"`) ||
		strings.Contains(h.Context, `"project_notes"`) || strings.Contains(h.Context, `"project_note_index"`) {
		t.Fatalf("optional with global: got %+v err=%v", h, err)
	}
	// Small optional notes still inline when they fit comfortably.
	small := map[string]string{"rule": "short"}
	h, err = (Input{Prompt: "ask", Notes: small, OptionalNotes: true}).Prepare()
	if err != nil || h.DeferredNotes != 0 || !strings.Contains(h.Context, `"short"`) {
		t.Fatalf("optional small notes: got %+v err=%v", h, err)
	}
}
