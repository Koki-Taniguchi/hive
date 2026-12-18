package agent

import (
	"math"
	"testing"
)

func TestThreadReadModesAreExclusive(t *testing.T) {
	for _, a := range []ToolInput{{}, {Offset: math.MaxInt}, {Request: "q", Role: "user"}, {Request: "r", Role: "assistant", ByteOffset: 1}} {
		if !a.ValidRead() {
			t.Fatal(a)
		}
	}
	for _, a := range []ToolInput{{Role: "user"}, {ByteOffset: 1}, {Offset: -1}, {Request: "q"}, {Request: "q", Role: "system"}, {Request: "r", Role: "assistant", ByteOffset: -1}, {Offset: 1, Request: "q", Role: "user"}} {
		if a.ValidRead() {
			t.Fatal(a)
		}
	}
}
