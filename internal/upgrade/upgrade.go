// Package upgrade coordinates manual updates of existing provider CLIs.
// It never runs an installer for a missing CLI or guesses a package manager.
package upgrade

import (
	"context"
	"errors"
	"fmt"
	"slices"
)

var providers = []string{"claude", "codex", "agy", "pi"}

// Targets validates the entire selection before the first side effect.
func Targets(names []string) ([]string, error) {
	if len(names) == 0 {
		return slices.Clone(providers), nil
	}
	var result []string
	for _, name := range names {
		if name == "antigravity" {
			name = "agy"
		}
		if !slices.Contains(providers, name) {
			return nil, fmt.Errorf("unknown provider %q (claude, codex, agy, pi)", name)
		}
		if !slices.Contains(result, name) {
			result = append(result, name)
		}
	}
	return result, nil
}

type Plan struct {
	Provider string   `json:"provider"`
	Path     string   `json:"path,omitempty"`
	Method   string   `json:"method,omitempty"`
	Program  string   `json:"program,omitempty"`
	Args     []string `json:"args,omitempty"`
}

type State string

const (
	Planned     State = "planned"
	OK          State = "ok"
	Missing     State = "missing"
	Unsupported State = "unsupported"
	Busy        State = "busy"
	Failed      State = "failed"
)

type Result struct {
	Plan
	State  State  `json:"state"`
	Reason string `json:"reason,omitempty"`
}

var ErrMissing = errors.New("provider is not on PATH")
var ErrUnknown = errors.New("unrecognized installation, update manually")

type Inspector interface {
	Inspect(name string) (Plan, error)
}
type Executor interface {
	Execute(context.Context, Plan) error
}
type Locker interface {
	TryUpgrade(context.Context, string) (release func(), acquired bool, err error)
}

type Service struct {
	Inspect Inspector
	Run     Executor
	Locks   Locker
}

func (s Service) one(ctx context.Context, name string, dry bool, progress func(Plan)) Result {
	v := Result{Plan: Plan{Provider: name}}
	fail := func(err error) Result {
		v.State, v.Reason = Failed, err.Error()
		return v
	}
	// Take the lease *before* inspecting mutable links. Plan-only mode never
	// starts a child or creates a file, including a lock file.
	if !dry {
		release, ok, err := s.Locks.TryUpgrade(ctx, name)
		if err != nil {
			return fail(err)
		}
		if !ok {
			v.State, v.Reason = Busy, "provider in use by hive"
			return v
		}
		defer release()
	}
	plan, err := s.Inspect.Inspect(name)
	v.Plan = plan
	if err != nil {
		v = fail(err)
		switch {
		case errors.Is(err, ErrMissing):
			v.State = Missing
		case errors.Is(err, ErrUnknown):
			v.State = Unsupported
		}
		return v
	}
	if dry {
		v.State = Planned
		return v
	}
	if progress != nil {
		progress(plan)
	}
	if err := s.Run.Execute(ctx, plan); err != nil {
		return fail(err)
	}
	v.State = OK
	return v
}

// Each provider has its own outcome. Failure of one updater does not hide
// or prevent the remaining attempts. Cancellation stops the batch.
func (s Service) Apply(ctx context.Context, names []string, dry bool, progress func(Plan)) ([]Result, error) {
	targets, err := Targets(names)
	if err != nil {
		return nil, err
	}
	results := make([]Result, 0, len(targets))
	for _, name := range targets {
		if err := ctx.Err(); err != nil {
			return results, err
		}
		results = append(results, s.one(ctx, name, dry, progress))
	}
	return results, ctx.Err()
}
