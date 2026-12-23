package history

import (
	"encoding/json"
	"maps"
	"slices"
)

// The index is quoted alongside conversation history. Names can be written
// by an agent. They never become part of system instructions or tool arguments.
type NoteIndex struct {
	Total int      `json:"total"`
	Names []string `json:"names,omitempty"`
}

func noteIndex(notes map[string]string, limit int) *NoteIndex {
	v := &NoteIndex{Total: len(notes)}
	raw, _ := json.Marshal(Snapshot{Index: v})
	if len(raw) > limit {
		return nil
	}
	// Account for the optional array, commas and the encoded strings exactly.
	left := limit - len(raw) - len(`,"names":[]`)
	for _, k := range slices.Sorted(maps.Keys(notes)) {
		text, _ := json.Marshal(k)
		cost := len(text)
		if len(v.Names) > 0 {
			cost++
		}
		if cost <= left {
			v.Names = append(v.Names, k)
			left -= cost
		}
	}
	return v
}

// ForAutomatic is only valid when the active agent can fetch the project
// notes on demand. Explicit global notes always apply in full.
func ForAutomatic(prompt string, turns []Exchange, notes, global map[string]string, window, limit int) (Handoff, error) {
	return automaticWithin(turns, notes, global, budgetFor(prompt, window, limit))
}

func automaticWithin(turns []Exchange, notes, global map[string]string, budget int) (Handoff, error) {
	return optionalWithin(turns, notes, global, budget, true)
}

func optionalNotesWithin(turns []Exchange, notes, global map[string]string, budget int) (Handoff, error) {
	return optionalWithin(turns, notes, global, budget, false)
}

func optionalWithin(turns []Exchange, notes, global map[string]string, budget int, withIndex bool) (Handoff, error) {
	if len(notes) == 0 {
		return turnWithin(turns, nil, global, budget)
	}
	raw, _ := json.Marshal(Snapshot{Memory: notes})
	if len(raw) <= budget/4 {
		base := Snapshot{Memory: notes, Global: global}
		if p, err := whole(turns, base, budget); err == nil && !p.missingLatest {
			return p.render(turns, base, budget), nil
		}
	}
	base := Snapshot{Global: global}
	if withIndex {
		base.Index = noteIndex(notes, min(4096, budget/4))
	}
	p, err := whole(turns, base, budget)
	if withIndex && (err != nil || p.missingLatest) {
		// A long index must not cost the latest exchange. Retry with a short one.
		base.Index = noteIndex(notes, min(2048, budget/8))
		p, err = whole(turns, base, budget)
	}
	if base.Index != nil && (err != nil || p.missingLatest) {
		// Prefer a full last exchange to an index. If both choices require
		// excerpts we still have room for a small index in most cases.
		bare := Snapshot{Global: global}
		alt, e := whole(turns, bare, budget)
		if err == nil && alt.missingLatest {
			with := p.render(turns, base, budget)
			if with.Excerpt {
				with.DeferredNotes = len(notes)
				return with, nil
			}
		}
		base, p, err = bare, alt, e
	}
	if err != nil {
		return Handoff{}, err
	}
	h := p.render(turns, base, budget)
	h.DeferredNotes = len(notes)
	return h, nil
}
