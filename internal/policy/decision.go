// Package policy contains deterministic decisions shared by live runs and replay.
// No decision reads a clock, touches a store, or asks a provider for information.
package policy

// Target includes the identity of the configured CLI profile, not its secrets.
type Target struct {
	Provider string `json:"provider"`
	Model    string `json:"model,omitempty"`
	Profile  string `json:"profile"`
}

// Anchor identifies the exact conversation prefix a native session represents.
// Clear changes Epoch. A project move, a profile switch, or a change in the
// selected memory also invalidates the provider's cached state.
type Anchor struct {
	Target  Target `json:"target"`
	Project string `json:"project"`
	Thread  string `json:"thread"`
	Epoch   uint64 `json:"epoch"`
	Head    uint64 `json:"head"`
	Memory  uint64 `json:"memory,omitempty"`
}

type Session struct {
	ID     string `json:"id"`
	At     Anchor `json:"at"`
	Window int    `json:"window,omitempty"`
	Used   int    `json:"used,omitempty"`
}

type Route string

const (
	Fresh   Route = "fresh"
	Resume  Route = "resume"
	Handoff Route = "handoff"
)

// A fresh epoch never imports text from an earlier epoch.
func Select(want Anchor, have Session, resumable bool) Route {
	if want.Head == 0 {
		return Fresh
	}
	if resumable && have.ID != "" && have.At == want {
		return Resume
	}
	return Handoff
}

type Admission uint8

const (
	Execute Admission = iota
	Replay
	Conflict
	Busy
)

// A receipt takes precedence over the state of any more recent turn.
func Admit(seen, identical, busy bool) Admission {
	if seen {
		if identical {
			return Replay
		}
		return Conflict
	}
	if busy {
		return Busy
	}
	return Execute
}

// An approval from another run, including a late answer, carries no authority.
// Each provider also has to support a one-shot grant for the requested action.
func AllowOnce(active, requested string, eligible, confirmed bool) bool {
	return active != "" && requested == active && eligible && confirmed
}
