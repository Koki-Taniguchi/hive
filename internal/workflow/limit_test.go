package workflow

import (
	_ "embed"
	"fmt"
	"strings"
	"testing"
)

//go:embed testdata/limit.txt
var limitCases string

func TestLimitMatchesLean(t *testing.T) {
	rows := strings.Split(strings.TrimSpace(limitCases), "\n")
	if len(rows) != 20 {
		t.Fatal(rows)
	}
	for _, row := range rows {
		def := validDef()
		var active, want int
		if _, err := fmt.Sscan(row, &def.MaxConcurrency, &active, &want); err != nil {
			t.Fatal(err)
		}
		if _, err := StartRun(def, "run", "", nil, active, t0); (err == nil) != (want == 1) {
			t.Errorf("%s: %v", row, err)
		}
	}
}
