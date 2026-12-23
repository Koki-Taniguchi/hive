// Package catalog defines thread visibility independently of storage and UI.
package catalog

import (
	"errors"
	"fmt"
	"time"
)

type Section string

const (
	Active   Section = ""
	Settled  Section = "settled"
	Snoozed  Section = "snoozed"
	Archived Section = "archived"
)

var (
	ErrArchived = errors.New("thread is archived; restore it first")
	ErrInUse    = errors.New("finish or cancel running and queued requests first")
	ErrUndo     = errors.New("no state change to undo in the last 5 seconds")
	ErrAction   = errors.New("unknown thread action")
	ErrTime     = errors.New("specify a positive duration, a future RFC3339 time, or forever")
)

type Position struct {
	Pinned  bool      `json:"pinned,omitempty"`
	Section Section   `json:"section,omitempty"`
	Until   time.Time `json:"until,omitzero"`
}

// Only the most recent reversible move can be undone. An explicit restore,
// new activity or another move invalidates the previous undo window.
type Layout struct {
	Position
	Previous  Position  `json:"previous,omitzero"`
	UndoUntil time.Time `json:"undo_until,omitzero"`
}

func (p Position) At(now time.Time) Position {
	if p.Section == Snoozed && !p.Until.IsZero() && !now.Before(p.Until) {
		return Position{Pinned: p.Pinned}
	}
	return p
}

func (l Layout) Wake() Layout {
	return Layout{Pinned: l.Pinned}
}

// Move is evaluated with the server's time inside the write transaction.
func (l Layout) Move(action string, until, now time.Time, inUse bool) (Layout, error) {
	before := l.Position.At(now)
	if action == "undo-state" {
		if !now.Before(l.UndoUntil) || now.Before(l.UndoUntil.Add(-5*time.Second)) {
			return l, ErrUndo
		}
		return Layout{Position: l.Previous.At(now)}, nil
	}
	if action == "restore" {
		// Only a temporary run is archived while in use.
		if inUse && before.Section == Archived {
			return l, ErrInUse
		}
		return l.Wake(), nil
	}
	if before.Section == Archived && action != "archive" {
		return l, ErrArchived
	}
	after := before
	switch action {
	case "pin", "unpin":
		after.Pinned = action == "pin"
	case "settle", "archive":
		if inUse {
			return l, ErrInUse
		}
		after.Section = Settled
		if action == "archive" {
			after.Section = Archived
		}
		after.Until = time.Time{}
	case "snooze":
		if !until.IsZero() && !until.After(now) {
			return l, ErrTime
		}
		after.Section = Snoozed
		after.Until = until.UTC()
	default:
		return l, ErrAction
	}
	if before == after {
		return l, nil
	}
	next := Layout{Position: after}
	if action != "pin" {
		next.Previous = before
		next.UndoUntil = now.Add(5 * time.Second)
	}
	return next, nil
}

// Deadline treats durations relative to the server clock. A zero time denotes
// an indefinite snooze, never a failed parse.
func Deadline(value string, now time.Time) (time.Time, error) {
	if value == "forever" {
		return time.Time{}, nil
	}
	if duration, err := time.ParseDuration(value); err == nil {
		if duration <= 0 {
			return time.Time{}, ErrTime
		}
		return now.Add(duration), nil
	}
	stamp, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("%w: %w", ErrTime, err)
	}
	if !stamp.After(now) {
		return time.Time{}, ErrTime
	}
	return stamp.UTC(), nil
}
