package history

import (
	"encoding/json"
	"slices"
)

// Work is what an agent did in one turn, so that the next one need not find
// it out again. The caller has removed credentials and bounded each text.
type Work struct {
	Request  string    `json:"request"`
	Commands []Command `json:"commands,omitempty"`
	Edited   []string  `json:"edited,omitempty"`
	Notes    []string  `json:"notes,omitempty"`
	Withheld int       `json:"withheld_commands,omitempty"`
	Older    int       `json:"older_commands,omitempty"` // left out for space
}

type Command struct {
	Run  string `json:"run"`
	Exit int    `json:"exit,omitempty"`
}

const (
	WorkTurns    = 3
	minWorkBytes = 512
)

// encodeWork keeps the latest turns and, in each, the latest commands. A turn
// may use half of what is left, and the oldest one all of it.
func encodeWork(work []Work, limit int) string {
	left := limit - len("[]")
	work = work[max(0, len(work)-WorkTurns):]
	var kept []json.RawMessage
	for i, w := range slices.Backward(work) {
		share := left
		if i > 0 {
			share /= 2
		}
		raw := w.within(share - len(","))
		if raw == nil {
			continue
		}
		kept = append(kept, raw)
		left -= len(raw) + len(",")
	}
	if len(kept) == 0 {
		return ""
	}
	slices.Reverse(kept)
	data, _ := json.Marshal(kept)
	return string(data)
}

func (w Work) within(limit int) []byte {
	commands, notes := w.Commands, w.Notes
	w.Commands, w.Notes, w.Older = nil, nil, len(commands)
	size := len(encodeJSON(w)) + len(`,"commands":[],"notes":[]`)
	// Notes are few and say more than a command. Leave most room to commands.
	w.Notes, size = latest(notes, size, min(limit, size+limit/4))
	w.Commands, _ = latest(commands, size, limit)
	w.Older -= len(w.Commands)
	if len(w.Commands) == 0 && len(w.Notes) == 0 && len(w.Edited) == 0 {
		return nil
	}
	if raw := encodeJSON(w); len(raw) <= limit {
		return raw
	}
	return nil
}

// latest returns the longest suffix that fits, and the size with it.
func latest[T any](items []T, size, limit int) ([]T, int) {
	start := len(items)
	for start > 0 {
		cost := len(encodeJSON(items[start-1])) + len(",")
		if size+cost > limit {
			break
		}
		size += cost
		start--
	}
	return items[start:], size
}

func encodeJSON(v any) []byte {
	raw, _ := json.Marshal(v)
	return raw
}

// prepareWithWork spends up to a quarter of the budget on the record of recent
// work, unless that would reduce the conversation to excerpts.
func (in Input) prepareWithWork(budget int) (Handoff, error) {
	h, err := in.prepare(budget)
	if err != nil || h.Context == "" || budget/4 < minWorkBytes {
		return h, err
	}
	work := encodeWork(in.Work, budget/4)
	if work == "" {
		return h, nil
	}
	const prefix, join = `{"recent_work":`, `,"history":`
	with, err := in.prepare(budget - len(prefix) - len(work) - len(join) - len("}"))
	if err != nil || with.Excerpt != h.Excerpt || with.missingLatest != h.missingLatest {
		return h, nil
	}
	with.Context = prefix + work + join + with.Context + "}"
	return with, nil
}
