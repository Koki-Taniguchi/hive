package history

import (
	"encoding/json"
	"strings"
	"testing"
)

// Include JSON keys, escaped bytes and the omitted counter. A steering message
// is inseparable from the exchange that owns it, even at the exact byte limit.
func TestSteeredHandoffAtSerializedBoundaries(t *testing.T) {
	x := []Exchange{
		{User: "first<&>", Assistant: strings.Repeat("long", 300), Outcome: "completed"},
		{User: "second", Assistant: "answer", Outcome: "completed", Steers: []Instruction{
			{Text: "方向を変更\n<more>", Delivery: "accepted"},
			{Text: "next", Delivery: "queued"},
		}},
	}
	for _, want := range []Snapshot{
		{Opening: x[0].User, Omitted: 2},
		{Opening: x[0].User, Recent: x[1:], Omitted: 1},
		{First: &x[0], Recent: x[1:]},
	} {
		raw, err := json.Marshal(want)
		if err != nil {
			t.Fatal(err)
		}
		for _, delta := range []int{-1, 0, 1} {
			n := len(raw) + delta
			if !check(t, x, nil, n) {
				t.Fatal(n)
			}
			if delta == 0 {
				got, count, err := Build("same", x, nil, 0, n)
				if err != nil || count != want.Omitted || got != string(raw) {
					t.Fatal(n, got, count, err)
				}
			}
		}
	}
}
