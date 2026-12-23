// Package history selects whole turns and explicitly marked excerpts for handoff.
// It does not invoke a model. One byte costs one token in this conservative
// estimate; the current prompt is never shortened.
package history

import (
	"encoding/json"
	"errors"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/mention"
)

const (
	MinBytes      = 1_024
	DefaultCap    = 64_000
	MaxBytes      = 64_000
	DefaultWindow = 128_000
)

type Exchange struct {
	Activity  *activity.Summary   `json:"activity,omitempty"`
	Imported  bool                `json:"imported,omitempty"`
	User      string              `json:"user"`
	Assistant string              `json:"assistant,omitempty"`
	Outcome   string              `json:"outcome"`
	Steers    []Instruction       `json:"steers,omitempty"`
	Files     []mention.Reference `json:"files,omitempty"`
}

type Instruction struct {
	Text     string `json:"text"`
	Delivery string `json:"delivery"`
}

type Snapshot struct {
	Index   *NoteIndex        `json:"project_note_index,omitempty"`
	Excerpt *Excerpt          `json:"excerpt,omitempty"`
	Memory  map[string]string `json:"project_notes,omitempty"`
	Global  map[string]string `json:"global_notes,omitempty"`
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
	return BuildWithMemory(prompt, turns, notes, nil, window, limit)
}

// BuildWithMemory selects complete exchanges, keeping the two opt-in scopes separate.
func BuildWithMemory(prompt string, turns []Exchange, notes, global map[string]string, window, limit int) (string, int, error) {
	p, err := whole(turns, Snapshot{Memory: notes, Global: global}, budgetFor(prompt, window, limit))
	return p.Context, p.Omitted, err
}

type plan struct {
	Context       string
	Omitted       int
	missingLatest bool
}

func (s Snapshot) encode() []byte {
	data, _ := json.Marshal(s)
	return data
}

// Establish the mandatory envelope before considering optional history.
func whole(turns []Exchange, selection Snapshot, budget int) (plan, error) {
	if len(turns) == 0 && len(selection.Memory) == 0 && len(selection.Global) == 0 && selection.Index == nil {
		return plan{}, nil
	}
	selection.Omitted = len(turns)
	data := selection.encode()
	if len(data) > budget {
		return plan{}, ErrBudget
	}
	if len(turns) == 0 {
		return plan{Context: string(data)}, nil
	}
	return selectWindow(turns, selection, data, budget), nil
}
