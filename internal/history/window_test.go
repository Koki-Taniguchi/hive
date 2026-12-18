package history

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/mention"
	"github.com/Koki-Taniguchi/hive/internal/testprop"
)

// Moving one more turn into the selected suffix can shorten the decimal
// count of omitted turns. The JSON envelope changes at 10 and 100.
func TestRecentSelectionAtOmissionDigitBoundaries(t *testing.T) {
	x := Exchange{User: "会話<&>", Assistant: "answer", Outcome: "completed"}
	turns := []Exchange{{User: "initial", Assistant: strings.Repeat("x", MaxBytes+1)}}
	for range 102 {
		turns = append(turns, x)
	}
	notes := map[string]string{"選択": "\\\n"}
	for _, pos := range []int{1, 2, 8, 9, 10, 11, 99, 100, 101, 102} {
		want := Snapshot{Memory: notes, Opening: "initial", Recent: turns[pos:], Omitted: pos}
		raw, _ := json.Marshal(want)
		for _, change := range []int{-1, 0, 1} {
			limit := len(raw) + change
			got, n, err := Build("now", turns, notes, 0, limit)
			if err != nil || len(got) > limit {
				t.Fatal(pos, limit, len(got), err)
			}
			if change < 0 {
				if n != pos+1 {
					t.Fatal("one byte short", pos, n)
				}
			} else if n != pos || got != string(raw) {
				t.Fatal("exact fit", pos, n, len(got), limit)
			}
		}
	}
}

func TestHistoryTextEstimateIncludesEverySteerInBytes(t *testing.T) {
	x := Exchange{User: "一", Assistant: "🧪", Steers: []Instruction{{Text: "a"}, {Text: "<&>"}}}
	if got := x.textBytes(); got != 11 {
		t.Fatal(got)
	}
	if (Exchange{}).textBytes() != 0 {
		t.Fatal("empty exchange")
	}
}

func TestEncodingBoundsAtEachField(t *testing.T) {
	x := Exchange{User: "x", Assistant: "reply", Outcome: "done",
		Steers: []Instruction{{Text: "next", Delivery: "queued"}},
		Files:  []mention.Reference{{Location: mention.Location{Path: "first.go"}, Comment: "質問"}, {Location: mention.Location{Path: "a"}}},
	}
	const minimum = len(`{"user":"x","outcome":"done"}`) + len("replynextqueuedfirst.go質問a")
	for _, delta := range []int{-1, 0, 1} {
		if x.mayFit(minimum+delta) != (delta >= 0) {
			t.Fatal(delta, x.textBytes())
		}
	}
	const cost = len(`,"first_request_only":"始め"`)
	if openingCandidate("始め", cost) != "始め" || openingCandidate("始め", cost-1) != "" {
		t.Fatal("incorrect opening threshold")
	}
	for n, want := range map[int]int{0: 1, 1: 1, 9: 1, 10: 2, 99: 2, 100: 3, 9999: 4, 1 << 30: 10} {
		if got := decimalSize(n); got != want {
			t.Fatal(n, got, want)
		}
	}
}

// A false negative here would silently omit an exchange that fits. Include
// attachment metadata and escaped user text, independent of the size formula.
func TestExactEncodingAlwaysClearsLowerBoundProperty(t *testing.T) {
	testprop.Config{Cases: 100}.Check(t, func(user, reply, comment string, line uint16) bool {
		x := Exchange{User: user, Assistant: reply, Outcome: "completed", Files: []mention.Reference{{Location: mention.Location{Path: "src/x", First: int(line) + 1, Last: int(line) + 1}, Comment: comment}}}
		raw, err := json.Marshal(x)
		if err != nil || !x.mayFit(len(raw)) {
			return false
		}
		if openingCandidate(user, len(Snapshot{Opening: user, Omitted: 2}.encode())-len(Snapshot{Omitted: 2}.encode())) != user {
			return false
		}
		turns := []Exchange{{User: "first", Assistant: "start"}, x}
		desired := Snapshot{First: &turns[0], Recent: turns[1:]}
		b := desired.encode()
		got, n, err := Build("q", turns, nil, 0, len(b))
		return err == nil && n == 0 && string(b) == got
	})
}

func BenchmarkHistoryWindow(b *testing.B) {
	for _, kind := range []string{"small", "escaped", "too-large"} {
		n := 2048
		msg := strings.Repeat("x", 64)
		switch kind {
		case "escaped":
			msg = strings.Repeat("会話<&>\n", 16)
		case "too-large":
			msg = strings.Repeat("x", 1<<20)
		}
		turns := make([]Exchange, n)
		for i := range turns {
			turns[i] = Exchange{User: "request", Assistant: msg, Outcome: "completed"}
		}
		b.Run(kind, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, _, err := Build("now", turns, nil, 0, MaxBytes); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
