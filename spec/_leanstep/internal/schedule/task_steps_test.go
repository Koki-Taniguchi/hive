package schedule

import (
	"encoding/json"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/leanstep"
)

type taskEvent struct {
	name      string
	now, time int
}

func (e taskEvent) MarshalJSON() ([]byte, error) {
	switch e.name {
	case "extra", "crash", "pause":
		return json.Marshal(e.name)
	case "edit":
		return json.Marshal(map[string]any{e.name: map[string]int{"now": e.now, "time": e.time}})
	}
	return json.Marshal(map[string]any{e.name: map[string]int{"now": e.now}})
}

type taskView struct {
	Next    *int `json:"next"`
	Paused  bool `json:"paused"`
	Ran     bool `json:"ran"`
	Running bool `json:"running"`
	Slots   int  `json:"slots"`
}

func TestTaskSteps(t *testing.T) {
	start := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	at := func(minute int) time.Time { return start.Add(time.Duration(minute) * time.Minute) }
	yes, no := true, false
	for _, kind := range []string{"once", "repeat"} {
		first := Task{ID: "t", Name: "t", Project: "/p", Prompt: "x", Kind: KindOnce, RunAt: at(5), NextRun: at(5)}
		if kind == "repeat" {
			first.Kind, first.IntervalSeconds, first.RunAt = KindInterval, 4*60, time.Time{}
		}
		leanstep.Random(t, leanstep.Start(t, "task", kind), 1, 10000, func(r *rand.Rand) []taskEvent {
			out := make([]taskEvent, 1+r.IntN(12))
			for i := range out {
				names := []string{"start", "start", "start", "finish", "finish", "extra", "crash", "edit", "pause", "resume"}
				out[i] = taskEvent{names[r.IntN(len(names))], r.IntN(16), r.IntN(16)}
			}
			return out
		}, func(events []taskEvent) (out []taskView, err error) {
			task := first
			var run *RunOutcome
			slots := map[time.Time]bool{} // for which a journal would have started a turn
			patch := func(p Patch, now int) {
				if err == nil {
					task, err = ApplyPatch(task, p, at(now))
				}
			}
			for _, e := range events {
				switch e.name {
				case "start":
					if run == nil && IsDue(task, at(e.now)) {
						run = &RunOutcome{Reply: "x", Slot: task.NextRun, Planned: task.NextRun}
						slots[task.NextRun] = true
					}
				case "extra":
					if run == nil {
						run = &RunOutcome{Reply: "x", Planned: task.NextRun}
					}
				case "finish":
					if run != nil {
						task, err = ApplyOutcome(task, *run, at(e.now))
						run = nil
					}
				case "crash":
					run = nil
				case "edit":
					if kind == "once" {
						runAt := at(e.time)
						patch(Patch{RunAt: &runAt}, e.now)
					} else {
						seconds := int64(e.time+1) * 60
						patch(Patch{IntervalSeconds: &seconds}, e.now)
					}
				case "pause":
					patch(Patch{Paused: &yes}, 0)
				case "resume":
					patch(Patch{Paused: &no}, e.now)
				}
				if err != nil {
					return nil, err
				}
				v := taskView{Paused: task.Paused, Ran: kind == "once" && task.RunCount > 0, Running: run != nil, Slots: len(slots)}
				if !task.NextRun.IsZero() {
					next := int(task.NextRun.Sub(start) / time.Minute)
					v.Next = &next
				}
				out = append(out, v)
			}
			return out, nil
		})
	}
}
