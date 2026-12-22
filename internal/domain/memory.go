package domain

import (
	"errors"
	"maps"
	"slices"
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
var ErrProtectedNote = errors.New("cannot overwrite or remove a manually authored or imported note")

type Author struct {
	FromPrompt bool      `json:"from_prompt,omitempty"`
	Provider   string    `json:"provider,omitempty"`
	Thread     string    `json:"thread,omitempty"`
	Run        string    `json:"run,omitempty"`
	At         time.Time `json:"at"`
}

// Automated reports whether this note was last written by an agent or prompt
// fallback rather than directly by a user.
func (a Author) Automated() bool {
	return a.FromPrompt || a.Provider != "" || a.Thread != "" || a.Run != ""
}

type PreviousNote struct {
	Name    string         `json:"name"`
	Value   string         `json:"value,omitempty"`
	By      Author         `json:"by,omitzero"`
	Removed []PreviousNote `json:"removed,omitempty"`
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
	m.Previous.Removed = slices.Clone(m.Previous.Removed)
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

func validNoteName(name string) bool {
	return strings.TrimSpace(name) != "" && len(name) <= 128 && utf8.ValidString(name) && strings.IndexFunc(name, unicode.IsControl) < 0
}

func validNoteBody(body string) bool {
	return strings.TrimSpace(body) != "" && utf8.ValidString(body)
}

func (m Memory) protected(name string) bool {
	_, ok := m.Notes[name]
	return ok && !m.Authors[name].Automated()
}

func setNote(m *Memory, name, body string, by Author) {
	if m.Notes == nil {
		m.Notes = make(map[string]string)
	}
	if m.Authors == nil {
		m.Authors = make(map[string]Author)
	}
	m.Notes[name] = body
	if by == (Author{}) {
		delete(m.Authors, name)
	} else {
		m.Authors[name] = by
	}
}

func withinNoteLimits(notes map[string]string) bool {
	total := 0
	for k, v := range notes {
		total += len(k) + len(v)
	}
	return len(notes) <= 128 && total <= 8192
}

// Change returns a new value. Empty note bodies are invalid, so the empty
// previous value unambiguously means this key did not exist.
func (m Memory) Change(name string, body *string, by Author, undo bool) (Memory, error) {
	return m.apply(name, body, nil, by, undo)
}

// Consolidate writes one note and atomically retires redundant automated notes.
// Manually authored or imported notes are never overwritten or removed by
// automated writers, and a single undo restores the prior target note along
// with every retired note.
func (m Memory) Consolidate(name, body string, replaces []string, by Author) (Memory, error) {
	return m.apply(name, &body, replaces, by, false)
}

func (m Memory) apply(name string, body *string, replaces []string, by Author, undo bool) (Memory, error) {
	var restore []PreviousNote
	if undo {
		if m.Previous.Name == "" || name != "" || body != nil {
			return Memory{}, errors.New("no matching memory edit to undo")
		}
		name, by = m.Previous.Name, m.Previous.By
		if m.Previous.Value != "" {
			body = &m.Previous.Value
		}
		restore = m.Previous.Removed
	}
	if !validNoteName(name) {
		return Memory{}, errors.New("invalid note name")
	}
	if body == nil {
		if _, ok := m.Notes[name]; !ok {
			return Memory{}, ErrNoteMissing
		}
	} else if !validNoteBody(*body) {
		return Memory{}, errors.New("empty or invalid note")
	}
	if !undo && by.Automated() && m.protected(name) {
		return Memory{}, ErrProtectedNote
	}
	var removed []PreviousNote
	if len(replaces) > 0 {
		seen := make(map[string]bool, len(replaces))
		removed = make([]PreviousNote, 0, len(replaces))
		for _, old := range replaces {
			if old == name || seen[old] || !validNoteName(old) {
				return Memory{}, errors.New("invalid replaced note name")
			}
			seen[old] = true
			val, ok := m.Notes[old]
			if !ok {
				return Memory{}, ErrNoteMissing
			}
			author := m.Authors[old]
			if !author.Automated() {
				return Memory{}, ErrProtectedNote
			}
			removed = append(removed, PreviousNote{Name: old, Value: val, By: author})
		}
	}
	next := m.Clone()
	next.Previous = PreviousNote{}
	if !undo {
		next.Previous = PreviousNote{Name: name, Value: m.Notes[name], By: m.Authors[name], Removed: removed}
	}
	for _, old := range replaces {
		delete(next.Notes, old)
		delete(next.Authors, old)
	}
	if body == nil {
		delete(next.Notes, name)
		delete(next.Authors, name)
	} else {
		setNote(&next, name, *body, by)
	}
	for _, item := range restore {
		setNote(&next, item.Name, item.Value, item.By)
	}
	if (body != nil || len(restore) > 0) && !withinNoteLimits(next.Notes) {
		return Memory{}, errors.New("notes exceed 128 entries or 8192 bytes in this scope")
	}
	next.Revision++
	return next, nil
}
