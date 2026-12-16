package policy_test

import (
	"fmt"
	"math/rand"
	"os"
	"strings"
	"testing"
	"testing/quick"

	"hive/internal/policy"
)

func TestLeanDecisions(t *testing.T) {
	data, err := os.ReadFile("testdata/decisions.txt")
	if err != nil {
		t.Fatal(err)
	}
	rows := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(rows) != 40 {
		t.Fatalf("want the full decision table, got %d rows", len(rows))
	}
	for _, row := range rows {
		parts := strings.Fields(row)
		kind, bits, want := parts[0], parts[1], parts[2]
		bit := func(i int) bool { return bits[i] == '1' }
		var got string
		switch kind {
		case "admit":
			got = [...]string{"execute", "replay", "conflict", "busy"}[policy.Admit(bit(0), bit(1), bit(2))]
		case "route":
			at := policy.Anchor{Head: 1, Thread: "t"}
			if bit(0) {
				at.Head = 0
			}
			session := policy.Session{At: at}
			if bit(2) {
				session.ID = "session"
			}
			if !bit(3) {
				session.At.Epoch++
			}
			got = string(policy.Select(at, session, bit(1)))
		case "grant":
			active := "active"
			if !bit(0) {
				active = ""
			}
			id := "stale"
			if bit(1) {
				id = active
			}
			got = fmt.Sprint(policy.AllowOnce(active, id, bit(2), bit(3)))
		default:
			t.Fatal(row)
		}
		if got != want {
			t.Errorf("%s: Go returned %s", row, got)
		}
	}
}

func TestAnyDifferentAnchorForcesHandoff(t *testing.T) {
	changed := []func(*policy.Anchor){
		func(a *policy.Anchor) { a.Project += "x" },
		func(a *policy.Anchor) { a.Thread += "x" },
		func(a *policy.Anchor) { a.Target.Provider += "x" },
		func(a *policy.Anchor) { a.Target.Model += "x" },
		func(a *policy.Anchor) { a.Target.Profile += "x" },
		func(a *policy.Anchor) { a.Memory++ },
		func(a *policy.Anchor) { a.Head++ },
		func(a *policy.Anchor) { a.Epoch++ },
	}
	check := func(a policy.Anchor) bool {
		a.Head |= 1
		have := policy.Session{ID: "id", At: a}
		if policy.Select(a, have, true) != policy.Resume {
			return false
		}
		for _, change := range changed {
			b := a
			change(&b)
			if b.Head != 0 && policy.Select(b, have, true) != policy.Handoff {
				return false
			}
		}
		return true
	}
	if err := quick.Check(check, &quick.Config{MaxCount: 256, Rand: rand.New(rand.NewSource(29))}); err != nil {
		t.Fatal(err)
	}
}
