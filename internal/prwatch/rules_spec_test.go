package prwatch

import (
	_ "embed"
	"fmt"
	"strings"
	"testing"
	"time"
)

//go:embed testdata/repair.txt
var repairCases string

func TestRepairsMatchLean(t *testing.T) {
	rows := strings.Split(strings.TrimSpace(repairCases), "\n")
	if len(rows) != 24 {
		t.Fatal(rows)
	}
	for _, row := range rows {
		var flags, want string
		var attempts, limit int
		if _, err := fmt.Sscan(row, &flags, &attempts, &limit, &want); err != nil {
			t.Fatal(row, err)
		}
		w := newWatch()
		w.Repair = Repair{Owner: "worker", Branch: "topic", Limit: limit, Attempts: attempts, State: "watching"}
		snap := open("a", Check{Name: "ci", State: CheckSuccess, Required: true})
		snap.Incomplete, snap.HeadBranch = flags[0] == '0', "other"
		if flags[1] == '1' {
			snap.HeadBranch = "topic"
		}
		if flags[2] == '1' {
			snap.Checks[0].State = CheckFailure
		}
		next, events, _, _ := Evaluate(w, snap, false, w.UpdatedAt.Add(time.Minute))
		d := PrepareDelivery(w, &next, events)
		used := next.Repair.Attempts - attempts
		if d.Repair != (want == "1") || used != strings.Count(want, "1") || next.Repair.Attempts > limit {
			t.Error(row, d, next.Repair)
		}
	}
}
