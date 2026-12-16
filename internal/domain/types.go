// Package domain defines values persisted by the orchestration use cases.
package domain

import (
	"errors"
	"time"

	"hive/internal/agent"
	"hive/internal/policy"
)

var (
	ErrBusy      = errors.New("thread already has a running turn")
	ErrConflict  = errors.New("request ID already used for different input")
	ErrStale     = errors.New("turn no longer owns this thread")
	ErrMissing   = errors.New("thread not found")
	ErrDuplicate = errors.New("receipt already exists")
)

type Thread struct {
	ID      string        `json:"id"`
	Project string        `json:"project"`
	Target  policy.Target `json:"target"`
	Epoch   uint64        `json:"epoch"`
	Head    uint64        `json:"head"`
	Active  string        `json:"active,omitempty"`
	Updated time.Time     `json:"updated"`
}

func (t Thread) Anchor(target policy.Target, memory uint64) policy.Anchor {
	return policy.Anchor{Thread: t.ID, Project: t.Project, Epoch: t.Epoch, Head: t.Head, Target: target, Memory: memory}
}

type Status string

const (
	Running     Status = "running"
	Completed   Status = "completed"
	Interrupted Status = "interrupted"
	Failed      Status = "failed"
)

// At identifies the conversation just before this turn.
type Turn struct {
	Key     string        `json:"key"`
	At      policy.Anchor `json:"at"`
	Route   policy.Route  `json:"route"`
	Prompt  string        `json:"prompt"`
	Omitted int           `json:"omitted,omitempty"`
	Started time.Time     `json:"started"`
	Ended   time.Time     `json:"ended,omitzero"`
	Status  Status        `json:"status"`
	Reply   agent.Result  `json:"reply"`
	Failure string        `json:"failure,omitempty"`
}

type Receipt struct {
	Key         string `json:"key"`
	Fingerprint string `json:"fingerprint"`
	Thread      string `json:"thread"`
}

// Effect reserves the right to submit exactly one attempt. An abandoned
// reservation is retired as interrupted, never automatically dispatched.
type Effect struct {
	Thread string `json:"thread"`
	Key    string `json:"key"`
}

type Memory struct {
	Project  string            `json:"project"`
	Revision uint64            `json:"revision"`
	Notes    map[string]string `json:"notes,omitempty"`
}
