package domain

import (
	"hive/internal/policy"
	"testing"
)

func TestAnchorUsesSelectedTarget(t *testing.T) {
	selected := policy.Target{Provider: "a", Model: "m", Profile: "p"}
	old := Thread{ID: "thread", Project: "/one", Target: policy.Target{Provider: "b"}, Epoch: 2, Head: 7}
	if got := old.Anchor(selected, 4); got != (policy.Anchor{Thread: "thread", Project: "/one", Target: selected, Epoch: 2, Head: 7, Memory: 4}) {
		t.Fatal(got)
	}
}
