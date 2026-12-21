package domain

import (
	"errors"
	"maps"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Absolute paths are project scopes. This reserved key cannot name one.
const GlobalMemory = "@global"

func ValidMemoryScope(scope string) bool {
	return scope == GlobalMemory || ValidProject(scope)
}

var ErrMemoryChanged = errors.New("memory changed; read its current revision before editing")
var ErrNoteMissing = errors.New("note not found")

type Author struct {
	FromPrompt bool      `json:"from_prompt,omitempty"`
	Provider   string    `json:"provider,omitempty"`
	Thread     string    `json:"thread,omitempty"`
	Run        string    `json:"run,omitempty"`
	At         time.Time `json:"at"`
}

type PreviousNote struct {
	Name  string `json:"name"`
	Value string `json:"value,omitempty"`
	By    Author `json:"by,omitzero"`
}

type Memory struct {
	// AutoSince is the revision that granted automatic project updates.
	// Zero disables the grant, including for already running agents.
	AutoSince uint64 `json:"auto_since,omitempty"`
	// AutoDisabled records an explicit per-project opt-out so default-on
	// auto-memory does not silently re-enable it on the next session.
	AutoDisabled bool              `json:"auto_disabled,omitempty"`
	Project      string            `json:"project"`
	Revision     uint64            `json:"revision"`
	Notes        map[string]string `json:"notes,omitempty"`
	Authors      map[string]Author `json:"authors,omitempty"`
	Previous     PreviousNote      `json:"previous,omitzero"`
}

func (m Memory) Clone() Memory {
	m.Notes = maps.Clone(m.Notes)
	m.Authors = maps.Clone(m.Authors)
	return m
}

// Select never exposes deleted values or metadata from other search hits.
func (m Memory) Select(name, query string) (Memory, error) {
	result := Memory{Project: m.Project, AutoSince: m.AutoSince, AutoDisabled: m.AutoDisabled, Revision: m.Revision, Notes: map[string]string{}, Authors: map[string]Author{}}
	query = strings.ToLower(query)
	include := func(key, body string) {
		// An empty query matches every key without inspecting the body.
		if !strings.Contains(strings.ToLower(key), query) && !strings.Contains(strings.ToLower(body), query) {
			return
		}
		result.Notes[key] = body
		if by, ok := m.Authors[key]; ok {
			result.Authors[key] = by
		}
	}
	if name != "" {
		body, ok := m.Notes[name]
		if !ok {
			return Memory{}, ErrNoteMissing
		}
		include(name, body)
	} else {
		for key, body := range m.Notes {
			include(key, body)
		}
	}
	return result, nil
}

// Change returns a new value. Empty note bodies are invalid, so the empty
// previous value unambiguously means this key did not exist.
func (m Memory) Change(name string, body *string, by Author, undo bool) (Memory, error) {
	if undo {
		if m.Previous.Name == "" || name != "" || body != nil {
			return Memory{}, errors.New("no matching memory edit to undo")
		}
		name, by = m.Previous.Name, m.Previous.By
		if m.Previous.Value != "" {
			body = &m.Previous.Value
		}
	}
	if strings.TrimSpace(name) == "" || len(name) > 128 || !utf8.ValidString(name) || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return Memory{}, errors.New("invalid note name")
	}
	next := m.Clone()
	next.Previous = PreviousNote{}
	if !undo {
		next.Previous = PreviousNote{Name: name, Value: m.Notes[name], By: m.Authors[name]}
	}
	if body == nil {
		if _, ok := m.Notes[name]; !ok {
			return Memory{}, ErrNoteMissing
		}
		delete(next.Notes, name)
		delete(next.Authors, name)
	} else {
		if strings.TrimSpace(*body) == "" || !utf8.ValidString(*body) {
			return Memory{}, errors.New("empty or invalid note")
		}
		if next.Notes == nil {
			next.Notes = make(map[string]string)
		}
		if next.Authors == nil {
			next.Authors = make(map[string]Author)
		}
		next.Notes[name] = *body
		if by == (Author{}) {
			delete(next.Authors, name)
		} else {
			next.Authors[name] = by
		}
		total := 0
		for k, v := range next.Notes {
			total += len(k) + len(v)
		}
		if len(next.Notes) > 128 || total > 8192 {
			return Memory{}, errors.New("notes exceed 128 entries or 8192 bytes in this scope")
		}
	}
	next.Revision++
	return next, nil
}
