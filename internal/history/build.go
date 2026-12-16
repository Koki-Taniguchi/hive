// Package history selects whole turns in chronological order for a handoff.
// It does not invoke a model. One byte costs one token in this conservative
// estimate; the current prompt is never shortened.
package history

import (
	"encoding/json"
	"errors"
	"sort"
)

const (
	DefaultCap    = 16_000
	MaxBytes      = 64_000
	DefaultWindow = 128_000
)

type Exchange struct {
	User      string `json:"user"`
	Assistant string `json:"assistant,omitempty"`
	Outcome   string `json:"outcome"`
}

type Snapshot struct {
	Memory  map[string]string `json:"project_notes,omitempty"`
	First   *Exchange         `json:"first,omitempty"`
	Opening string            `json:"first_request_only,omitempty"`
	Recent  []Exchange        `json:"recent,omitempty"`
	Omitted int               `json:"omitted,omitempty"`
}

var ErrBudget = errors.New("message or selected memory exceeds context budget")

// Reserve room for the reply and provider overhead. For small windows,
// reserve at most half instead of rejecting even a tiny conversation.
func Available(window int) int {
	return window - min(window/2, max(16_000, window/4))
}

// Build uses the original request and recent exchanges. The independent byte
// ceiling applies to the serialized context, including JSON escaping.
func Build(prompt string, turns []Exchange, notes map[string]string, window, limit int) (string, int, error) {
	if len(turns) == 0 && len(notes) == 0 {
		return "", 0, nil
	}
	if window <= 0 {
		window = DefaultWindow
	}
	if limit == 0 {
		limit = DefaultCap
	}
	room := Available(window) - len(prompt)
	// Reserve room for the label delimiting the portable context.
	budget := min(limit, MaxBytes, room-256)
	selection := Snapshot{Memory: notes, Omitted: len(turns)}
	encode := func() []byte {
		data, _ := json.Marshal(selection)
		return data
	}
	data := encode()
	if len(data) > budget {
		return "", 0, ErrBudget
	}
	if len(turns) == 0 {
		return string(data), 0, nil
	}
	// A request-only opening still counts as one omitted exchange. Keeping
	// the distinction explicit avoids claiming a handoff was lossless.
	if len(turns[0].User) <= budget {
		selection.Opening = turns[0].User
		if len(encode()) > budget {
			selection.Opening = ""
		}
	}
	// Sum encoded sizes to bound the search without ever encoding all past
	// turns. The final test includes field names, note escaping and counters.
	start := len(turns)
	remaining := budget
	for start > 1 {
		x := turns[start-1]
		if len(x.User)+len(x.Assistant) > remaining {
			break
		}
		item, _ := json.Marshal(x)
		remaining -= len(item)
		if remaining < 0 {
			break
		}
		start--
	}
	pack := func(pos int) []byte {
		selection.Recent = turns[pos:]
		selection.Omitted = pos
		return encode()
	}
	start += sort.Search(len(turns)-start, func(n int) bool {
		return len(pack(start+n)) <= budget
	})
	data = pack(start)
	if len(turns[0].User)+len(turns[0].Assistant) <= budget {
		selection.Opening = ""
		selection.First = &turns[0]
		selection.Omitted--
		if full := encode(); len(full) <= budget {
			return string(full), start - 1, nil
		}
	}
	return string(data), start, nil
}
