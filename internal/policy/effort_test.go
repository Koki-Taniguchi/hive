package policy

import (
	"slices"
	"testing"
)

func TestEffortValidationAndName(t *testing.T) {
	want := []Effort{EffortLow, EffortMedium, EffortHigh, EffortXHigh, EffortMax}
	if !slices.Equal(Efforts(), want) {
		t.Fatalf("Efforts = %v", Efforts())
	}
	if EffortNone.Name() != "default" || EffortHigh.Name() != "high" {
		t.Fatal("unexpected effort names")
	}
	for _, valid := range append([]Effort{EffortNone}, want...) {
		if err := valid.Validate(); err != nil {
			t.Errorf("valid effort %q failed: %v", valid, err)
		}
		if err := valid.ValidateFor("claude"); err != nil {
			t.Errorf("valid effort %q failed for claude: %v", valid, err)
		}
	}
	for _, extra := range []Effort{EffortUltra, EffortPersistent} {
		if extra.ValidateFor("codex") != nil || extra.ValidateFor("agy") == nil {
			t.Fatal(extra)
		}
	}
	for _, bad := range []Effort{"turbo", "HIGH", "--effort", "none"} {
		if err := bad.Validate(); err == nil {
			t.Errorf("invalid effort %q accepted", bad)
		}
		if err := bad.ValidateFor("codex"); err == nil {
			t.Errorf("invalid effort %q accepted for codex", bad)
		}
	}
}
