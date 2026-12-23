package history

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/mention"
)

// Input is a view of a single visible conversation. Compacted counts turns
// from the start, not journal offsets. It can never reference a hidden epoch.
type Input struct {
	Prompt        string
	Files         mention.Batch
	Turns         []Exchange
	Work          []Work
	Notes, Global map[string]string
	Window, Limit int
	Automatic     bool
	OptionalNotes bool
	Compacted     int
	Summary       string
}

var ErrBoundary = errors.New("invalid conversation compaction boundary")

// Prepare gives old turns a separate ceiling, then spends the remaining
// budget on later turns. Repeated compaction starts from the original texts.
// No summaries, memory values or user instructions are stored by this step.
func (in Input) Prepare() (Handoff, error) {
	room := historyRoom(len(in.Prompt), in.Window)
	if in.Files.Empty() {
		return in.prepareWithWork(historyLimit(room, in.Limit))
	}
	// Files belong to the current request. Reserve their exact encoded
	// length before choosing older messages, without charging the history
	// limit for them or treating their contents as prompt instructions.
	const prefix, join = `{"files":`, `,"history":`
	room -= len(prefix) + len(in.Files.Content()) + len("}")
	if room < 0 {
		return Handoff{}, ErrBudget
	}
	h, err := in.prepareWithWork(historyLimit(room-len(join), in.Limit))
	if err != nil {
		return Handoff{}, err
	}
	if h.Context == "" {
		h.Context = prefix + in.Files.Content() + "}"
	} else {
		h.Context = prefix + in.Files.Content() + join + h.Context + "}"
	}
	return h, nil
}

func (in Input) prepare(budget int) (Handoff, error) {
	if in.Compacted < 0 || in.Compacted > len(in.Turns) {
		return Handoff{}, ErrBoundary
	}
	build := turnWithin
	if in.Automatic {
		build = automaticWithin
	} else if in.OptionalNotes {
		build = optionalNotesWithin
	}
	prefix, tail := in.Turns[:in.Compacted], in.Turns[in.Compacted:]
	run := func(limit int) (Handoff, error) { return build(tail, in.Notes, in.Global, limit) }
	if len(prefix) == 0 {
		return run(budget)
	}
	fallback := func() (Handoff, error) {
		h, err := run(budget)
		if err != nil {
			return Handoff{}, err
		}
		h.Omitted += len(prefix)
		return h, nil
	}
	if budget < MinBytes {
		if len(tail) == 0 {
			return build(prefix, in.Notes, in.Global, budget)
		}
		return fallback()
	}
	// Keep enough room for an excerpt even with a very small history cap.
	limit := max(768, budget/4)
	// The prefix has no mandatory notes. Its initial envelope contains
	// only the omission count (at most 19 digits), well below 768 bytes.
	base := Snapshot{Omitted: len(prefix)}
	old := selectWindow(prefix, base, base.encode(), limit).render(prefix, Snapshot{}, limit)
	type combined struct {
		Summary string          `json:"summary,omitempty"`
		Earlier json.RawMessage `json:"earlier"`
		Current json.RawMessage `json:"current,omitempty"`
	}
	summary := in.Summary
	if maxSummary := min(4000, budget/3); len(summary) > maxSummary {
		summary = strings.ToValidUTF8(summary[:maxSummary], "")
	}
	group := combined{Summary: summary, Earlier: json.RawMessage(old.Context)}
	extra := 0
	if summary != "" {
		encodedSummary, _ := json.Marshal(summary)
		extra = len(`"summary":,`) + len(encodedSummary)
	}
	remaining := budget - len(old.Context) - extra - len(`{"earlier":,"current":}`)
	now, err := run(remaining)
	// A tiny budget should not turn a complete recent exchange into an
	// excerpt just to retain older history. Explicit memories have priority.
	if err != nil || now.Excerpt || now.missingLatest {
		return fallback()
	}
	group.Current = json.RawMessage(now.Context)
	data, _ := json.Marshal(group)
	now.Context = string(data)
	now.Omitted += old.Omitted
	now.Excerpt = old.Excerpt
	return now, nil
}
