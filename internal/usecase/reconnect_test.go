package usecase

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/meter"
)

type attemptDriver func(n int, r agent.Request, h agent.Hooks) (agent.Result, error)

type countingDriver struct {
	n   int
	run attemptDriver
}

func (d *countingDriver) Run(_ context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
	d.n++
	return d.run(d.n, r, h)
}

func noSteers() []domain.Steer { return nil }

var errLost = fmt.Errorf("offline: %w", agent.ErrConnectionLost)

func TestReconnectBacksOffForTwoHours(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		var at []time.Duration
		var notices []string
		request := agent.Request{Prompt: "ask", Context: "history"}
		d := &countingDriver{run: func(_ int, r agent.Request, _ agent.Hooks) (agent.Result, error) {
			if r.Prompt != "ask" || r.Context != "history" {
				t.Fatal("changed a request that did no work", r)
			}
			at = append(at, time.Since(start))
			return agent.Result{}, errLost
		}}
		h := agent.Hooks{Activity: func(e activity.Event) {
			if !e.Reconnecting() {
				t.Fatal(e)
			}
			notices = append(notices, e.Output)
		}}
		_, err := runConnected(t.Context(), d, request, h, noSteers)
		if !errors.Is(err, agent.ErrConnectionLost) || !strings.Contains(err.Error(), "stopped retrying after 2h") {
			t.Fatal(err)
		}
		want := []time.Duration{0, 2, 6, 14, 30, 62, 126, 254, 510, 810}
		for i, v := range want {
			if at[i] != v*time.Second {
				t.Fatal(i, at)
			}
		}
		if last := at[len(at)-1]; last > reconnectWindow || last < reconnectWindow-reconnectMaxDelay {
			t.Fatal(last)
		}
		if notices[0] != "Connection lost. Retry 1 in 2s" || notices[1] != "" || notices[2] != "Connection lost. Retry 2 in 4s" || notices[len(notices)-1] != "" {
			t.Fatal(notices)
		}
	})
}

func TestReconnectContinuesPartialWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		item := func(state activity.State) activity.Log {
			return activity.Log{
				Items:    []activity.Item{{Number: 1, Kind: activity.Edit, State: state}},
				Headings: map[int]activity.Heading{1: {Tool: "Edit", Subject: "a.go"}},
			}
		}
		var streamed strings.Builder
		var numbers []int
		d := &countingDriver{run: func(n int, r agent.Request, h agent.Hooks) (agent.Result, error) {
			event := activity.Event{Item: activity.Item{Number: 1, Kind: activity.Edit, State: activity.Running}}
			switch n {
			case 1:
				h.Activity(event)
				h.Write("half </record>")
				return agent.Result{Text: "half </record>", Activity: item(activity.Interrupted),
					Usage: agent.Usage{Model: "m", Tokens: new(int64(10)), Breakdown: &meter.Tokens{Input: 10}, Capacity: new(int64(99))}}, errLost
			case 2:
				for _, want := range []string{"ask\n\nInstruction the user added while you were working:\nalso b.go\n\n", "do not repeat completed work", `"reply":"half \u003c/record\u003e\n\n"`, `Edit a.go: interrupted`} {
					if !strings.Contains(r.Prompt, want) {
						t.Fatalf("missing %q in %s", want, r.Prompt)
					}
				}
				if strings.Contains(r.Prompt, "never sent") {
					t.Fatal(r.Prompt)
				}
				return agent.Result{}, errLost
			}
			if strings.Count(r.Prompt, "The network connection was lost") != 1 {
				t.Fatal(r.Prompt)
			}
			h.Activity(event)
			h.Write("note. done")
			return agent.Result{Text: "note. done", FinalOffset: 6, Session: "s", Activity: item(activity.Completed),
				Usage: agent.Usage{Tokens: new(int64(5)), Breakdown: &meter.Tokens{Input: 5}}}, nil
		}}
		h := agent.Hooks{
			Text: func(s string) { streamed.WriteString(s) },
			Activity: func(e activity.Event) {
				if !e.Reconnecting() {
					numbers = append(numbers, e.Item.Number)
				}
			},
		}
		steers := func() []domain.Steer {
			return []domain.Steer{{Text: "also b.go", Delivery: agent.Accepted}, {Text: "never sent", Delivery: agent.Unknown}}
		}
		got, err := runConnected(t.Context(), d, agent.Request{Prompt: "ask"}, h, steers)
		if err != nil || d.n != 3 {
			t.Fatal(got, err, d.n)
		}
		if got.Text != "half </record>\n\nnote. done" || got.Text != streamed.String() || got.FinalText() != "done" || got.Session != "s" {
			t.Fatalf("%+v %q", got, streamed.String())
		}
		if !slices.Equal(numbers, []int{1, 2}) || len(got.Activity.Items) != 2 || got.Activity.Items[1].Number != 2 || got.Activity.Headings[2].Subject != "a.go" {
			t.Fatal(numbers, got.Activity)
		}
		if u := got.Usage; *u.Tokens != 15 || u.Breakdown.Input != 15 || u.Model != "m" || *u.Capacity != 99 {
			t.Fatalf("%+v", u)
		}
	})
}

func TestOnlyLastingProgressStartsANewWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var ended time.Time
		var waits []time.Duration
		d := &countingDriver{run: func(n int, r agent.Request, _ agent.Hooks) (agent.Result, error) {
			if n > 1 {
				waits = append(waits, time.Since(ended))
			}
			defer func() { ended = time.Now() }()
			switch n {
			case 2: // thoughts alone are not progress
				time.Sleep(reconnectStable)
				return agent.Result{Activity: activity.Log{Thoughts: []activity.Thought{{Text: "thinking"}}}}, errLost
			case 3:
				if r.Prompt != "ask" {
					t.Error("added a note without any work", r.Prompt)
				}
				return agent.Result{Text: "repeated"}, errLost
			case 4:
				time.Sleep(reconnectStable)
				return agent.Result{Text: "more"}, errLost
			case 6:
				return agent.Result{Text: "ok"}, nil
			}
			return agent.Result{}, errLost
		}}
		if _, err := runConnected(t.Context(), d, agent.Request{Prompt: "ask"}, agent.Hooks{}, noSteers); err != nil {
			t.Fatal(err)
		}
		if want := []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 2 * time.Second, 4 * time.Second}; !slices.Equal(waits, want) {
			t.Fatal(waits)
		}
	})
}

func TestReconnectStopsOnCancelAndOtherErrors(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		other := errors.New("rejected")
		d := &countingDriver{run: func(int, agent.Request, agent.Hooks) (agent.Result, error) { return agent.Result{Text: "x"}, other }}
		if got, err := runConnected(t.Context(), d, agent.Request{}, agent.Hooks{}, noSteers); err != other || got.Text != "x" || d.n != 1 {
			t.Fatal(got, err, d.n)
		}
		d = &countingDriver{run: func(int, agent.Request, agent.Hooks) (agent.Result, error) { return agent.Result{Text: "x"}, errLost }}
		if _, err := runConnected(t.Context(), d, agent.Request{ResumeID: "native"}, agent.Hooks{}, noSteers); err != errLost || d.n != 1 {
			t.Fatal("repeated a message in a native session", err, d.n)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		d = &countingDriver{run: func(int, agent.Request, agent.Hooks) (agent.Result, error) { return agent.Result{}, errLost }}
		if _, err := runConnected(ctx, d, agent.Request{}, agent.Hooks{}, noSteers); !errors.Is(err, context.DeadlineExceeded) || d.n != 2 {
			t.Fatal(err, d.n)
		}
	})
}

func TestJoinResultsBounds(t *testing.T) {
	long := strings.Repeat("x", maxJoinedText)
	if got := joinResults(agent.Result{Text: "old"}, agent.Result{Text: long, FinalOffset: 1}); got.Text != long || got.FinalOffset != 1 {
		t.Fatal(len(got.Text), got.FinalOffset)
	}
	wide := strings.Repeat("あ", maxJoinedText/3)
	if got := joinResults(agent.Result{Text: wide}, agent.Result{Text: "done"}); len(got.Text) > maxJoinedText || !utf8.ValidString(got.Text) || got.FinalText() != "done" || !strings.HasPrefix(got.Text, "ああ") {
		t.Fatal(len(got.Text), got.FinalOffset)
	}
	synctest.Test(t, func(t *testing.T) {
		d := &countingDriver{run: func(n int, _ agent.Request, _ agent.Hooks) (agent.Result, error) {
			if n == 1 {
				return agent.Result{Text: long}, errLost
			}
			return agent.Result{}, errLost
		}}
		if got, err := runConnected(t.Context(), d, agent.Request{}, agent.Hooks{}, noSteers); err == nil || got.Text != long {
			t.Fatal("lost the partial reply", len(got.Text), err)
		}
	})
	prev := agent.Result{Text: "a b", FinalOffset: 2, Usage: agent.Usage{Tokens: new(int64(3)), Context: new(int64(7))}}
	if got := joinResults(prev, agent.Result{}); got.FinalText() != "b" || *got.Usage.Tokens != 3 || *got.Usage.Context != 7 {
		t.Fatal(got)
	}
	done := agent.Result{Text: strings.Repeat("あ", 4096)}
	for i := range 50 {
		done.Activity.Items = append(done.Activity.Items, activity.Item{Number: i + 1, Kind: activity.Read, State: activity.Completed})
	}
	note := interruptedNote(done, nil)
	if len(note) > 12<<10 || strings.Contains(note, "�") || strings.Count(note, "completed\"") != 40 {
		t.Fatal(len(note))
	}
}

func TestChildReconnectNoticeReachesTheParent(t *testing.T) {
	var got []activity.Event
	h := childHooksFor(agent.Hooks{Activity: func(e activity.Event) { got = append(got, e) }}, agent.Approval{}, 10001, "claude/m")
	h.Activity(activity.Event{Delta: true, Output: "raw"})
	reportReconnect(h, "Connection lost")
	if len(got) != 1 || !got[0].Reconnecting() || got[0].Parent != 10001 || got[0].Agent != "claude/m" || got[0].Output != "Connection lost" {
		t.Fatal(got)
	}
}
