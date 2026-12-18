package domain

import (
	"errors"
	"slices"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

var ErrSteerLimit = errors.New("turn exceeds 32 steering requests or 512 KiB of steering text")

// An empty delivery means a request has not been seen. An unrecognized
// reply to an actual write must never allow another write for the same ID.
func confirmedDelivery(d agent.Delivery) agent.Delivery {
	switch d {
	case agent.Accepted, agent.Queued, agent.Rejected:
		return d
	default:
		return agent.Unknown
	}
}

// SteerDelivery handles retries even after the provider has stopped.
func (t Turn) SteerDelivery(key, text string) (agent.Delivery, error) {
	for _, step := range t.Steers {
		if step.Key != key {
			continue
		}
		if step.Text != text {
			return "", ErrConflict
		}
		if step.Delivery == agent.Pending && t.Status == Running {
			return agent.Pending, nil
		}
		return confirmedDelivery(step.Delivery), nil
	}
	return "", nil
}

// SteerReservation binds the two journal writes to the same turn, text and
// timestamp. Pending and resolved records do not share the appended slice.
type SteerReservation struct {
	original Turn
	step     Steer
}

// ReserveSteer returns an existing delivery for a replay. Only a nil error
// with no prior delivery permits the caller to save and dispatch a new step.
func (t Turn) ReserveSteer(key, text string, at time.Time) (SteerReservation, agent.Delivery, error) {
	if t.Status != Running {
		return SteerReservation{}, "", ErrStale
	}
	if !ValidKey(key) {
		return SteerReservation{}, "", errors.New("invalid steering ID")
	}
	if err := ValidatePrompt(text); err != nil {
		return SteerReservation{}, "", err
	}
	if prior, err := t.SteerDelivery(key, text); err != nil || prior != "" {
		return SteerReservation{}, prior, err
	}
	size := len(text)
	for _, step := range t.Steers {
		size += len(step.Text)
	}
	if len(t.Steers) >= 32 || size > 512<<10 {
		return SteerReservation{}, "", ErrSteerLimit
	}
	return SteerReservation{original: t, step: Steer{Key: key, Text: text, At: at.UTC()}}, "", nil
}

func (s SteerReservation) record(d agent.Delivery) Turn {
	t, step := s.original, s.step
	step.Delivery = d
	t.Steers = append(slices.Clip(t.Steers), step)
	return t
}

func (s SteerReservation) Pending() Turn { return s.record(agent.Pending) }

func (s SteerReservation) Resolve(reply agent.Delivery) (Turn, agent.Delivery) {
	d := confirmedDelivery(reply)
	return s.record(d), d
}
