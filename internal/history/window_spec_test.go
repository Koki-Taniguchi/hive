package history

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

//go:embed testdata/window.txt
var historyWindows string

func TestRecentHistoryMatchesLeanAndEncodedSize(t *testing.T) {
	rows := strings.Split(strings.TrimSpace(historyWindows), "\n")
	if len(rows) != 177 {
		t.Fatal(len(rows))
	}
	for _, row := range rows {
		var count, free, want int
		if _, err := fmt.Sscan(row, &count, &free, &want); err != nil {
			t.Fatal(row, err)
		}
		turns := make([]Exchange, count)
		for i := range turns {
			turns[i] = Exchange{User: []string{"a", "あ", "<"}[i%3], Outcome: "completed"}
		}
		size := func(start int) int {
			raw, _ := json.Marshal(Snapshot{Omitted: start, Recent: turns[start:]})
			return len(raw)
		}
		budget := size(count) + free
		got := recentStart(turns, free)
		if got != want || size(got) > budget || got > 1 && size(got-1) <= budget {
			t.Fatalf("count=%d free=%d want=%d got=%d", count, free, want, got)
		}
	}
}
