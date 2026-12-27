package activity

import (
	"slices"
	"strings"
	"testing"
)

func TestValidStepStatus(t *testing.T) {
	for _, s := range []StepStatus{StepPending, StepInProgress, StepDone, StepSkipped, StepFailed} {
		if !ValidStepStatus(s) {
			t.Fatalf("expected valid status %q", s)
		}
	}
	for _, s := range []StepStatus{"", "running", "completed", "DONE", "unknown"} {
		if ValidStepStatus(s) {
			t.Fatalf("expected invalid status %q", s)
		}
	}
}

func TestValidateStepsNormalizationAndBounds(t *testing.T) {
	in := []Step{
		{Title: "  Inspect\tcodebase\n", Status: StepDone},
		{Title: "\x1b[31mImplement\x7f tool\x1f!", Status: StepInProgress},
		{Title: strings.Repeat("あ", MaxStepTitleSize), Status: StepPending},
		{Title: "Optional step", Status: StepSkipped},
		{Title: "Retry check", Status: StepFailed},
	}
	got, ok := ValidateSteps(in)
	if !ok {
		t.Fatal("expected valid steps")
	}
	want := []Step{
		{Title: "Inspect codebase", Status: StepDone},
		{Title: "[31mImplement tool !", Status: StepInProgress},
		{Title: strings.Repeat("あ", MaxStepTitleSize), Status: StepPending},
		{Title: "Optional step", Status: StepSkipped},
		{Title: "Retry check", Status: StepFailed},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	// Caller slice must not be mutated.
	if in[0].Title != "  Inspect\tcodebase\n" {
		t.Fatalf("input mutated: %q", in[0].Title)
	}

	// Exactly MaxSteps is allowed.
	maxSteps := make([]Step, MaxSteps)
	for i := range maxSteps {
		maxSteps[i] = Step{Title: "step", Status: StepPending}
	}
	if got, ok := ValidateSteps(maxSteps); !ok || len(got) != MaxSteps {
		t.Fatalf("expected %d steps to be valid, got len=%d ok=%v", MaxSteps, len(got), ok)
	}

	// Invalid cases: empty, too many, bad status, blank title, invalid UTF-8, >MaxStepTitleSize runes.
	tooMany := append(slices.Clone(maxSteps), Step{Title: "overflow", Status: StepPending})
	for _, bad := range [][]Step{
		nil,
		{},
		tooMany,
		{{Title: "ok", Status: "bogus"}},
		{{Title: "", Status: StepPending}},
		{{Title: "   \n\t\x1b", Status: StepPending}},
		{{Title: "bad\xffutf8", Status: StepPending}},
		{{Title: strings.Repeat("x", MaxStepTitleSize+1), Status: StepPending}},
		{{Title: strings.Repeat("あ", MaxStepTitleSize+1), Status: StepPending}},
	} {
		if got, ok := ValidateSteps(bad); ok || got != nil {
			t.Fatalf("expected invalid for %+v, got %+v", bad, got)
		}
	}
	for _, raw := range []string{
		"bad\xffutf8",
		"",
		"   \x1f\x7f",
		strings.Repeat("x", MaxStepTitleSize+1),
	} {
		if title, ok := normalizeStepTitle(raw); ok || title != "" {
			t.Fatalf("normalizeStepTitle(%q) = (%q, %v), want empty false", raw, title, ok)
		}
	}
}

func TestEncodeAndDecodeSteps(t *testing.T) {
	steps := []Step{
		{Title: "  Read specs  ", Status: StepDone},
		{Title: "Write code", Status: StepInProgress},
		{Title: "Run tests", Status: StepPending},
	}
	encoded := EncodeSteps(steps)
	if encoded == "" {
		t.Fatal("expected non-empty encoded steps")
	}
	decoded, ok := DecodeSteps(encoded)
	if !ok {
		t.Fatalf("failed to decode %q", encoded)
	}
	want := []Step{
		{Title: "Read specs", Status: StepDone},
		{Title: "Write code", Status: StepInProgress},
		{Title: "Run tests", Status: StepPending},
	}
	if !slices.Equal(decoded, want) {
		t.Fatalf("got %+v, want %+v", decoded, want)
	}

	if got := EncodeSteps(nil); got != "" {
		t.Fatalf("expected empty string for invalid steps, got %q", got)
	}
	for _, raw := range []string{
		"",
		"   ",
		"{",
		"[]",
		`[{"title":"","status":"pending"}]`,
		`[{"title":"ok","status":"bad"}]`,
	} {
		if got, ok := DecodeSteps(raw); ok || got != nil {
			t.Fatalf("expected decode failure for %q, got %+v", raw, got)
		}
	}
}

func TestStepSummary(t *testing.T) {
	steps := []Step{
		{Title: "Step 1", Status: StepDone},
		{Title: "Step 2", Status: StepSkipped},
		{Title: "Step 3", Status: StepInProgress},
		{Title: "Step 4", Status: StepInProgress},
		{Title: "Step 5", Status: StepDone},
		{Title: "Step 6", Status: StepFailed},
		{Title: "Step 7", Status: StepPending},
	}
	done, total, active := StepSummary(steps)
	if done != 2 || total != 7 || active != "Step 3" {
		t.Fatalf("got (%d, %d, %q), want (2, 7, %q)", done, total, active, "Step 3")
	}

	done, total, active = StepSummary([]Step{{Title: "All done", Status: StepDone}})
	if done != 1 || total != 1 || active != "" {
		t.Fatalf("got (%d, %d, %q), want (1, 1, %q)", done, total, active, "")
	}
}

func TestStepGap(t *testing.T) {
	prev := []Step{{"design", StepDone}, {"write", StepInProgress}, {"verify", StepPending}}
	if StepGap(prev, []Step{{"write", StepDone}}) == "" || StepGap(prev, []Step{{"verify", StepPending}}) == "" {
		t.Fatal("dropped unfinished step was ignored")
	}
	if StepGap(prev, []Step{{"verify", StepSkipped}, {"write", StepDone}}) != "" || StepGap(nil, prev) != "" {
		t.Fatal("explicit or initial plan change warned")
	}
	if StepGap([]Step{{"write", StepInProgress}}, []Step{{"write", StepDone}}) != "" {
		t.Fatal("retained step warned")
	}
	if StepGap([]Step{{"write", StepInProgress}}, []Step{{"other", StepDone}}) == "" {
		t.Fatal("replaced step was ignored")
	}
}
