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
	}
	for _, bad := range []Effort{"ultra", "HIGH", "--effort", "none"} {
		if err := bad.Validate(); err == nil {
			t.Errorf("invalid effort %q accepted", bad)
		}
	}
}
