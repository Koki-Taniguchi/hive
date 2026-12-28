package queue

import (
	"encoding/json"
	"math/rand/v2"
	"strconv"
	"testing"

	"github.com/Koki-Taniguchi/leanstep"
)

// waitEvent has no server if it is zero.
type waitEvent struct {
	name        string
	key, server int
}

func (e waitEvent) MarshalJSON() ([]byte, error) {
	if e.name == "pause" {
		return json.Marshal(e.name)
	}
	args := map[string]any{}
	if e.key != 0 {
		args["key"] = e.key
	}
	if e.name != "remove" {
		args["server"] = number(name(e.server))
	}
	return json.Marshal(map[string]any{e.name: args})
}

type waitView struct {
	Keys    []int `json:"keys"`
	Owner   *int  `json:"owner"`
	Once    bool  `json:"once"`
	Started *int  `json:"started"`
}

func name(n int) string {
	if n == 0 {
		return ""
	}
	return strconv.Itoa(n)
}

func number(s string) *int {
	if s == "" {
		return nil
	}
	n, _ := strconv.Atoi(s)
	return &n
}

func TestWaitingSteps(t *testing.T) {
	model := leanstep.Start(t, "waiting")
	events := []waitEvent{
		{"add", 1, 1}, {"add", 2, 1}, {"add", 3, 0}, {"pause", 0, 0}, {"resume", 0, 1}, {"resume", 0, 0},
		{"now", 1, 1}, {"now", 2, 1}, {"now", 3, 2}, {"remove", 1, 0}, {"remove", 2, 0}, {"take", 0, 1}, {"take", 0, 2},
	}
	replay := func(events []waitEvent) (out []waitView, err error) {
		var s State
		for _, e := range events {
			key, server := name(e.key), name(e.server)
			started := ""
			// A refused event returns the state as it was.
			switch e.name {
			case "add":
				s, _ = s.Add(key, server)
			case "pause":
				s = s.Pause()
			case "resume":
				s, _ = s.Resume(server)
			case "now":
				s, _ = s.Now(key, server)
			case "remove":
				s, _ = s.Remove(key)
			case "take": // as a server does when it starts a turn
				if started = s.Next(server); started != "" {
					if s, err = s.Remove(started); err != nil {
						return nil, err
					}
				}
			}
			v := waitView{Keys: []int{}, Owner: number(s.Owner), Once: s.Once, Started: number(started)}
			for _, k := range s.Keys {
				v.Keys = append(v.Keys, *number(k))
			}
			out = append(out, v)
		}
		return out, nil
	}
	leanstep.All(t, model, 3, events, replay)
	leanstep.Random(t, model, 1, 10000, func(r *rand.Rand) []waitEvent {
		out := make([]waitEvent, 4+r.IntN(12))
		for i := range out {
			out[i] = events[r.IntN(len(events))]
		}
		return out
	}, replay)
}
