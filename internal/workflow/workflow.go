// Package workflow decides the steps of durable multi-step workflows (CFG-15).
// A run is plain data that is saved after every transition, so a restarted
// server continues from the saved step. Code steps exchange JSON with an
// external process (J-02 (b)). Nothing here reads a clock or runs a step.
package workflow

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

type TriggerKind string

const (
	TriggerManual   TriggerKind = "manual"
	TriggerSchedule TriggerKind = "schedule"
	TriggerWebhook  TriggerKind = "webhook"
	TriggerPR       TriggerKind = "pr_event"
)

type StepKind string

const (
	StepAgent    StepKind = "agent"
	StepCode     StepKind = "code"
	StepApproval StepKind = "approval"
)

// FailurePolicy applies after a step has used up its retries. Empty means
// OnFailStop.
type FailurePolicy string

const (
	OnFailStop     FailurePolicy = "fail"
	OnFailPause    FailurePolicy = "pause"
	OnFailContinue FailurePolicy = "continue"
)

var (
	ErrInvalidDefinition = errors.New("invalid workflow definition")
	ErrConcurrencyLimit  = errors.New("workflow concurrency limit reached")
	ErrInvalidRun        = errors.New("invalid workflow run")
	ErrInvalidTransition = errors.New("invalid workflow run transition")
)

// Step is one stage of a workflow. Agent steps use Prompt, code steps run
// Command with Args, and approval steps ask Question. A non-empty OutputKey
// names the top-level state key that receives the step output.
type Step struct {
	ID        string        `json:"id"`
	Name      string        `json:"name,omitempty"`
	Kind      StepKind      `json:"kind"`
	Prompt    string        `json:"prompt,omitempty"`
	Command   string        `json:"command,omitempty"`
	Args      []string      `json:"args,omitempty"`
	Provider  string        `json:"provider,omitempty"`
	Model     string        `json:"model,omitempty"`
	Effort    string        `json:"effort,omitempty"`
	Mode      string        `json:"mode,omitempty"`
	Question  string        `json:"question,omitempty"`
	Options   []string      `json:"options,omitempty"`
	Retries   int           `json:"retries,omitempty"`
	OnFailure FailurePolicy `json:"on_failure,omitempty"`
	OutputKey string        `json:"output_key,omitempty"`
}

// Definition is a saved workflow. MaxConcurrency <= 0 allows one active run.
type Definition struct {
	ID             string        `json:"id"`
	Name           string        `json:"name"`
	Description    string        `json:"description,omitempty"`
	Project        string        `json:"project"`
	Tags           []string      `json:"tags,omitempty"`
	Triggers       []TriggerKind `json:"triggers,omitempty"`
	MaxConcurrency int           `json:"max_concurrency,omitempty"`
	Steps          []Step        `json:"steps"`
	CreatedAt      time.Time     `json:"created_at,omitzero"`
	UpdatedAt      time.Time     `json:"updated_at,omitzero"`
}

// Validate checks the definition invariants that every run relies on.
func (d Definition) Validate() error {
	for _, f := range [][2]string{{"id", d.ID}, {"name", d.Name}, {"project", d.Project}} {
		if strings.TrimSpace(f[1]) == "" {
			return fmt.Errorf("%w: %s is required", ErrInvalidDefinition, f[0])
		}
	}
	if d.MaxConcurrency < 0 {
		return fmt.Errorf("%w: max_concurrency must not be negative", ErrInvalidDefinition)
	}
	for _, t := range d.Triggers {
		switch t {
		case TriggerManual, TriggerSchedule, TriggerWebhook, TriggerPR:
		default:
			return fmt.Errorf("%w: unsupported trigger %q", ErrInvalidDefinition, t)
		}
	}
	if len(d.Steps) == 0 {
		return fmt.Errorf("%w: at least one step is required", ErrInvalidDefinition)
	}
	seen := make(map[string]bool, len(d.Steps))
	for i, s := range d.Steps {
		if strings.TrimSpace(s.ID) == "" {
			return fmt.Errorf("%w: step %d: id is required", ErrInvalidDefinition, i)
		}
		if seen[s.ID] {
			return fmt.Errorf("%w: duplicate step id %q", ErrInvalidDefinition, s.ID)
		}
		seen[s.ID] = true
		if err := s.validate(); err != nil {
			return fmt.Errorf("%w: step %q: %v", ErrInvalidDefinition, s.ID, err)
		}
	}
	return nil
}

func (s Step) validate() error {
	var field, value string
	switch s.Kind {
	case StepAgent:
		field, value = "prompt", s.Prompt
	case StepCode:
		field, value = "command", s.Command
	case StepApproval:
		field, value = "question", s.Question
	default:
		return fmt.Errorf("unsupported kind %q", s.Kind)
	}
	if strings.TrimSpace(value) == "" {
		return fmt.Errorf("%s is required for %s steps", field, s.Kind)
	}
	if s.Retries < 0 {
		return errors.New("retries must not be negative")
	}
	switch s.OnFailure {
	case "", OnFailStop, OnFailPause, OnFailContinue:
	default:
		return fmt.Errorf("unsupported on_failure %q", s.OnFailure)
	}
	// RenderTemplate reads "a.b" as a nested path, so a dotted key could never
	// be rendered.
	if strings.Contains(s.OutputKey, ".") {
		return fmt.Errorf("output_key %q must not contain '.'", s.OutputKey)
	}
	return nil
}
