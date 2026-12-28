package schedule

import (
	"testing"
	"time"
	_ "time/tzdata"
)

func TestCronAroundClockChanges(t *testing.T) {
	for _, tc := range []struct {
		zone, expr string
		after      string // the time before the first run
		want       []string
	}{
		// The hour from 1:00 is repeated in New York, the one from 2:00 in Berlin.
		{"America/New_York", "30 1 * * *", "2026-10-31T12:00:00Z", []string{"2026-11-01T05:30:00Z", "2026-11-02T06:30:00Z"}},
		{"America/New_York", "@hourly", "2026-11-01T04:30:00Z", []string{"2026-11-01T05:00:00Z", "2026-11-01T06:00:00Z", "2026-11-01T07:00:00Z"}},
		{"America/New_York", "0 */1 * * *", "2026-11-01T04:30:00Z", []string{"2026-11-01T05:00:00Z", "2026-11-01T06:00:00Z", "2026-11-01T07:00:00Z"}},
		{"America/New_York", "0 0-23 * * *", "2026-11-01T04:30:00Z", []string{"2026-11-01T05:00:00Z", "2026-11-01T06:00:00Z", "2026-11-01T07:00:00Z"}},
		{"America/New_York", "0 0-11,12-23 * * *", "2026-11-01T04:30:00Z", []string{"2026-11-01T05:00:00Z", "2026-11-01T06:00:00Z", "2026-11-01T07:00:00Z"}},
		{"America/New_York", "0 */2 * * *", "2026-11-01T04:30:00Z", []string{"2026-11-01T07:00:00Z"}},
		{"America/New_York", "0 9 * * *", "2026-10-31T12:00:00Z", []string{"2026-10-31T13:00:00Z", "2026-11-01T14:00:00Z"}},
		{"Europe/Berlin", "30 2 * * *", "2026-10-24T12:00:00Z", []string{"2026-10-25T00:30:00Z", "2026-10-26T01:30:00Z"}},
		// 2:30 does not exist on the day that the clocks go forward.
		{"America/New_York", "30 2 * * *", "2026-03-07T12:00:00Z", []string{"2026-03-09T06:30:00Z"}},
		// Neither does midnight in Havana.
		{"America/Havana", "30 0 * * *", "2026-03-07T12:00:00Z", []string{"2026-03-09T04:30:00Z"}},
		{"Asia/Tokyo", "0 9 * * *", "2026-11-01T00:00:00Z", []string{"2026-11-02T00:00:00Z"}},
	} {
		t.Run(tc.zone+" "+tc.expr, func(t *testing.T) {
			zone, err := time.LoadLocation(tc.zone)
			if err != nil {
				t.Fatal(err)
			}
			c, err := ParseCron(tc.expr)
			if err != nil {
				t.Fatal(err)
			}
			at, err := time.Parse(time.RFC3339, tc.after)
			if err != nil {
				t.Fatal(err)
			}
			found := make(chan time.Time)
			for _, want := range tc.want {
				go func(after time.Time) { next, _ := c.Next(after.In(zone)); found <- next }(at)
				select {
				case at = <-found:
				case <-time.After(2 * time.Second):
					t.Fatal("no next run found")
				}
				if got := at.UTC().Format(time.RFC3339); got != want {
					t.Fatalf("got %s, want %s", got, want)
				}
			}
		})
	}
}

func TestClockStepDoesNotRepeatASlot(t *testing.T) {
	slot := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	back := slot.Add(-2 * time.Minute)
	daily := Task{ID: "d", Name: "d", Project: "/p", Prompt: "x", Kind: KindCron, Cron: "0 9 * * *", NextRun: slot}
	every := Task{ID: "e", Name: "e", Project: "/p", Prompt: "x", Kind: KindInterval, IntervalSeconds: 60, NextRun: slot}
	for _, tc := range []struct {
		name string
		task Task
		slot time.Time
		now  time.Time
		want time.Time
	}{
		{"daily", daily, slot, back, slot.AddDate(0, 0, 1)},
		{"interval", every, slot, back, slot.Add(time.Minute)},
		{"clock went on", daily, slot, slot.Add(25 * time.Hour), slot.AddDate(0, 0, 2)},
		// A run on request leaves the planned slot alone.
		{"on request", daily, time.Time{}, back, slot},
	} {
		got, err := ApplyOutcome(tc.task, RunOutcome{Reply: "ok", Slot: tc.slot, Planned: tc.task.NextRun}, tc.now)
		if err != nil || !got.NextRun.Equal(tc.want) || !got.LastRun.Equal(tc.now) {
			t.Errorf("%s: next run %v, want %v (%v)", tc.name, got.NextRun, tc.want, err)
		}
	}
}
