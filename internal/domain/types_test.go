package domain

import (
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/policy"
)

func TestAnchorUsesSelectedTarget(t *testing.T) {
	selected := policy.Target{Provider: "a", Model: "m", Profile: "p"}
	old := Thread{ID: "thread", Project: "/one", Target: policy.Target{Provider: "b"}, Epoch: 2, Head: 7}
	if got := old.Anchor(selected, 4); got != (policy.Anchor{Thread: "thread", Project: "/one", Target: selected, Epoch: 2, Head: 7, Memory: 4}) {
		t.Fatal(got)
	}
}

func TestMatchesRequestRequiresBothNonemptyIdentifiers(t *testing.T) {
	for _, tc := range []struct {
		thread, key, id, run string
		want                 bool
	}{
		{"root", "run", "root", "run", true},
		{"root", "run", "root", "other", false},
		{"root", "run", "other", "run", false},
		{"root", "run", "run", "root", false},
		{"", "run", "", "run", false},
		{"root", "", "root", "", false},
		{"", "", "", "", false},
	} {
		v := Turn{Key: tc.key, At: policy.Anchor{Thread: tc.thread}}
		if got := v.MatchesRequest(tc.id, tc.run); got != tc.want {
			t.Fatal(tc, got)
		}
	}
}

func TestNextPermission(t *testing.T) {
	v := Turn{Status: Completed, At: policy.Anchor{Permission: policy.Auto}}
	if v.NextPermission() != policy.Auto {
		t.Fatal(v)
	}
	for _, status := range []Status{Running, Interrupted, Failed, Completed} {
		for _, queued := range []bool{false, true} {
			for _, mode := range []policy.Permission{policy.AcceptEdits, policy.Bypass, ""} {
				v.Status, v.Queued, v.At.Permission = status, queued, mode
				want := policy.Permission("")
				if status == Completed && !queued && mode == policy.AcceptEdits {
					want = mode
				}
				if v.NextPermission() != want {
					t.Fatal(v)
				}
			}
		}
	}
}
