package provider

import (
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

// The two protocols share question text and option labels. Codex replies
// use opaque IDs. Claude keys each answer by the original question text.
type promptQuestion struct {
	ID          string
	Header      string
	Question    string
	Options     []agent.Option
	IsSecret    bool
	IsOther     bool
	MultiSelect bool
}

type questionBatch struct {
	Questions  []promptQuestion
	IsBlocking bool
}

func (b questionBatch) collect(h agent.Hooks, key string, codex bool) object {
	if len(b.Questions) == 0 || len(b.Questions) > 4 {
		return nil
	}
	used := make(map[string]bool)
	ids := make([]string, len(b.Questions))
	prompts := make([]agent.Question, len(b.Questions))
	// Validate the entire batch before displaying even its first question.
	for i, raw := range b.Questions {
		id := raw.Question
		q := agent.Question{Run: key, Header: raw.Header, Text: raw.Question, Options: raw.Options}
		if codex {
			id = raw.ID
			q.Origin = "codex"
			q.Freeform = raw.IsOther || len(raw.Options) == 0
			q.ConfirmSend = true
			if raw.MultiSelect || len(id) > 512 {
				return nil
			}
		} else {
			q.Origin = "claude"
			q.Freeform = true
			q.Multiple = raw.MultiSelect
			if len(raw.Options) < 2 || len(raw.Options) > 4 {
				return nil
			}
		}
		if raw.IsSecret || strings.TrimSpace(id) == "" || used[id] || !q.Valid() {
			return nil
		}
		ids[i], prompts[i], used[id] = id, q, true
	}
	answers := object{}
	for i, prompt := range prompts {
		values := h.Answer(prompt)
		if len(values) == 0 {
			return nil
		}
		switch {
		case codex:
			answers[ids[i]] = object{"answers": values}
		case len(values) == 1:
			answers[ids[i]] = values[0]
		default:
			answers[ids[i]] = values
		}
	}
	return answers
}

func (s *codexTurn) questions(raw json.RawMessage, current bool) object {
	var b questionBatch
	if current && utf8.Valid(raw) && decode(raw, &b) == nil && b.IsBlocking {
		if answers := b.collect(s.hooks, s.req.Key, true); answers != nil {
			return object{"answers": answers}
		}
	}
	return object{"answers": object{}}
}

func claudeQuestion(raw json.RawMessage, h agent.Hooks, key string) object {
	var input struct {
		Questions json.RawMessage `json:"questions"`
		Answers   json.RawMessage `json:"answers"`
		Response  json.RawMessage `json:"response"`
	}
	var b questionBatch
	if utf8.Valid(raw) && decode(raw, &input) == nil && input.Answers == nil && input.Response == nil && decode(input.Questions, &b.Questions) == nil {
		if answers := b.collect(h, key, false); answers != nil {
			return object{"behavior": "allow", "updatedInput": object{"questions": input.Questions, "answers": answers}}
		}
	}
	return object{"behavior": "deny", "message": "user did not answer"}
}
