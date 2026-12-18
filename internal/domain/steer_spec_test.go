package domain

import (
	_ "embed"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

//go:embed testdata/steering.txt
var steeringCases string

func TestSteeringMatchesLean(t *testing.T) {
	rows := strings.Split(strings.TrimSpace(steeringCases), "\n")
	if len(rows) != 72 {
		t.Fatal("incomplete steering table", len(rows))
	}
	padding := strings.Repeat("x", 120_000)
	for _, row := range rows {
		var count, used int
		var running, seen, same bool
		var want string
		if _, err := fmt.Sscan(row, &count, &used, &running, &seen, &same, &want); err != nil {
			t.Fatal(row, err)
		}
		const text = "response"
		turn := Turn{Status: Completed, Steers: []Steer{{Key: "old", Text: text, Delivery: agent.Accepted}}}
		if running {
			turn.Status = Running
		}
		remaining := used - len(text)
		for i := 1; i < count; i++ {
			size := remaining / (count - i)
			turn.Steers = append(turn.Steers, Steer{Key: strconv.Itoa(i), Text: padding[:size], Delivery: agent.Rejected})
			remaining -= size
		}
		key, body := "new", text
		if seen {
			key = "old"
			if !same {
				body = "distinct"
			}
		}
		_, prior, err := turn.ReserveSteer(key, body, time.Time{})
		got := map[error]string{ErrStale: "stale", ErrConflict: "conflict", ErrSteerLimit: "limit"}[err]
		if err == nil {
			got = map[agent.Delivery]string{"": "send", agent.Accepted: "replay"}[prior]
		}
		if got != want || err != nil && prior != "" {
			t.Fatalf("%s: got %q delivery=%q err=%v", row, got, prior, err)
		}
	}
}
