package agent

import (
	"math"
	"testing"
)

func TestReportedWindowUsesOnlyBoundedPositiveValues(t *testing.T) {
	if (Usage{}).Window() != 0 {
		t.Fatal("unknown capacity")
	}
	for n, want := range map[int64]int{math.MinInt64: 0, -1: 0, 0: 0, 1: 1, 65536: 65536, 1 << 30: 1 << 30, 1<<30 + 1: 0, math.MaxInt64: 0} {
		if got := (Usage{Capacity: &n}).Window(); got != want {
			t.Error(n, got, want)
		}
	}
}
