package usecase

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
)

func TestReconnectRepeatedTextStopsAtWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		const maxAttempts = 100
		d := &countingDriver{run: func(n int, _ agent.Request, _ agent.Hooks) (agent.Result, error) {
			if n > maxAttempts {
				return agent.Result{}, fmt.Errorf("exceeded %d attempts after %s", maxAttempts, time.Since(start))
			}
			time.Sleep(reconnectStable)
			return agent.Result{Text: "connecting..."}, errLost
		}}
		_, err := runConnected(t.Context(), d, agent.Request{Prompt: "ask"}, agent.Hooks{}, noSteers)
		if !errors.Is(err, agent.ErrConnectionLost) || !strings.Contains(err.Error(), "stopped retrying after 2h") {
			t.Fatalf("err = %v (attempts=%d, elapsed=%s), want stopped retrying after 2h", err, d.n, time.Since(start))
		}
		if elapsed := time.Since(start); elapsed > reconnectWindow+reconnectStable+reconnectMaxDelay {
			t.Fatalf("elapsed = %s (attempts=%d), exceeded 2h retry window", elapsed, d.n)
		}
	})
}

func TestReconnectRepeatedActivityStopsAtWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		const maxAttempts = 100
		sameAct := activity.Log{
			Items:    []activity.Item{{Number: 1, Kind: activity.Read, State: activity.Completed}},
			Headings: map[int]activity.Heading{1: {Tool: "Read", Subject: "a.go"}},
		}
		d := &countingDriver{run: func(n int, _ agent.Request, _ agent.Hooks) (agent.Result, error) {
			if n > maxAttempts {
				return agent.Result{}, fmt.Errorf("exceeded %d attempts after %s", maxAttempts, time.Since(start))
			}
			time.Sleep(reconnectStable)
			return agent.Result{Activity: sameAct}, errLost
		}}
		_, err := runConnected(t.Context(), d, agent.Request{Prompt: "ask"}, agent.Hooks{}, noSteers)
		if !errors.Is(err, agent.ErrConnectionLost) || !strings.Contains(err.Error(), "stopped retrying after 2h") {
			t.Fatalf("err = %v (attempts=%d, elapsed=%s), want stopped retrying after 2h", err, d.n, time.Since(start))
		}
	})
}

func TestReconnectNewOutputRestartsWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var ended time.Time
		var waits []time.Duration
		d := &countingDriver{run: func(n int, _ agent.Request, _ agent.Hooks) (agent.Result, error) {
			if n > 1 {
				waits = append(waits, time.Since(ended))
			}
			defer func() { ended = time.Now() }()
			switch n {
			case 1:
				time.Sleep(reconnectStable)
				return agent.Result{Text: "step 1"}, errLost
			case 2:
				// Identical output does NOT reset backoff (2s -> 4s).
				time.Sleep(reconnectStable)
				return agent.Result{Text: "step 1"}, errLost
			case 3:
				// Genuinely new output after reconnectStable resets backoff back to 2s.
				time.Sleep(reconnectStable)
				return agent.Result{Text: "step 2"}, errLost
			default:
				return agent.Result{Text: "done"}, nil
			}
		}}
		if _, err := runConnected(t.Context(), d, agent.Request{Prompt: "ask"}, agent.Hooks{}, noSteers); err != nil {
			t.Fatal(err)
		}
		want := []time.Duration{2 * time.Second, 4 * time.Second, 2 * time.Second}
		if !slices.Equal(waits, want) {
			t.Fatalf("waits = %v, want %v", waits, want)
		}
	})
}
