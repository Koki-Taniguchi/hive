// Package queue defines the per-thread order of waiting requests. The prompts
// live separately, so moving a key never rewrites every prompt in the journal.
package queue

import (
	"errors"
	"slices"
)

const Limit = 100

var (
	ErrFull    = errors.New("queue limit of 100 requests reached")
	ErrMissing = errors.New("request is no longer in this queue")
	ErrEmpty   = errors.New("queue is empty")
	ErrKey     = errors.New("empty or duplicate queue key")
	ErrOwner   = errors.New("dispatch requires hive serve")
)

// State is a value. Transitions return new snapshots and never edit the input.
// Owner is a fresh server instance ID, never an authentication credential.
// A server restart therefore pauses old queues without a startup rewrite.
type State struct {
	Keys  []string `json:"keys,omitempty"`
	Owner string   `json:"owner,omitempty"`
	Once  bool     `json:"once,omitempty"`
}

func (s State) Clone() State {
	s.Keys = slices.Clone(s.Keys)
	return s
}

func (s State) Next(server string) string {
	if server == "" || server != s.Owner || len(s.Keys) == 0 {
		return ""
	}
	return s.Keys[0]
}

func (s State) Add(key, server string) (State, error) {
	if key == "" || slices.Contains(s.Keys, key) {
		return s, ErrKey
	}
	if len(s.Keys) >= Limit {
		return s, ErrFull
	}
	if len(s.Keys) == 0 {
		s.Owner = server
	}
	s.Keys = append(slices.Clip(s.Keys), key)
	return s, nil
}

func (s State) Pause() State {
	s.Owner = ""
	s.Once = false
	return s
}

func (s State) Resume(server string) (State, error) {
	if server == "" {
		return s, ErrOwner
	}
	if len(s.Keys) == 0 {
		return s, ErrEmpty
	}
	s.Owner = server
	s.Once = false
	return s, nil
}

// Now makes key the next turn. On a paused queue only that one turn is
// released. An in-flight turn is never preempted.
func (s State) Now(key, server string) (State, error) {
	if server == "" {
		return s, ErrOwner
	}
	i := slices.Index(s.Keys, key)
	if i < 0 {
		return s, ErrMissing
	}
	s.Once = s.Once || s.Next(server) == ""
	s.Owner = server
	s = s.Clone()
	copy(s.Keys[1:], s.Keys[:i])
	s.Keys[0] = key
	return s, nil
}

// Remove handles both cancellation and atomic transfer to a running turn.
// Removing the one-shot head must never release the following request.
func (s State) Remove(key string) (State, error) {
	i := slices.Index(s.Keys, key)
	if i < 0 {
		return s, ErrMissing
	}
	if len(s.Keys) == 1 {
		return State{}, nil
	}
	if i == 0 && s.Once {
		s = s.Pause()
	}
	s.Keys = slices.Delete(slices.Clone(s.Keys), i, i+1)
	return s, nil
}
