package usecase

import (
	"errors"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

var ErrPlanUnavailable = errors.New("this CLI does not support plan mode")

// A normal send may explicitly return to work with a permission selection.
// A queue must never silently turn pending questions into executable tasks,
// including when another queued request is moved to the front.
func (c Submit) planning(t domain.Thread, caps agent.Capabilities, queued bool) (bool, error) {
	if (c.Plan || t.Plan && queued) && c.Permission != "" {
		return false, errors.New("to change permissions during plan mode, empty the queue and use a normal send")
	}
	if !c.Plan && (!t.Plan || c.Permission != "") {
		return false, nil
	}
	if !caps.Plan {
		return false, ErrPlanUnavailable
	}
	if c.WriteMemory {
		return false, errors.New("cannot write memory in plan mode")
	}
	return true, nil
}

type runOptions struct {
	connection agent.Connection
	mode       policy.Permission
	plan       bool
}

// The registry is the only dependency. Resolve the same provider that was
// checked against the private preferences, even in a scratch directory.
func (s *Service) selectRun(thread domain.Thread, c Submit, settings domain.Settings, queued bool) (runOptions, error) {
	name := c.Provider
	if name == "" {
		name = thread.Target.Provider
	}
	chosen := settings.Choose(thread.Project, name)
	if chosen.Disabled {
		return runOptions{}, s.disabled(chosen.Provider)
	}
	if err := c.Effort.ValidateFor(chosen.Provider); err != nil {
		return runOptions{}, err
	}
	requested := c.Permission
	// A new, directly opened project conversation can inherit private
	// defaults. A fork, clear, queued run or delegated task never inherits
	// elevated permissions from the project or its parent.
	if c.Thread == "" && c.Parent == "" && !c.Scratch && !queued {
		if c.Model == "" {
			c.Model = chosen.Model
		}
		if requested == "" {
			requested = chosen.Permission
		}
	}
	conn, err := s.resolve(thread, chosen.Provider, c.Model)
	if err != nil {
		return runOptions{}, err
	}
	plan, err := c.planning(thread, conn.Capabilities, queued)
	if err != nil {
		return runOptions{}, err
	}
	if plan || c.ReadOnly {
		requested = policy.Default
	}
	if plan || !c.Files.Empty() || c.ShellContext != "" {
		conn.Resumable = false
	}
	mode, err := policy.SelectPermission(thread.Target, conn.Target, thread.Permission, requested, queued)
	if err != nil {
		return runOptions{}, err
	}
	if c.ReadOnly {
		mode = ""
	}
	if err := s.mayRun(conn.Target, mode); err != nil {
		return runOptions{}, err
	}
	// Do not inherit a stronger choice made in another terminal after the
	// current client displayed the conversation. A downgrade is safe.
	if c.Permission == "" && c.ExpectedPermission != "" && mode != "" && mode != c.ExpectedPermission {
		return runOptions{}, ErrChanged
	}
	return runOptions{connection: conn, mode: mode, plan: plan}, nil
}
