package domain

import (
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/Koki-Taniguchi/hive/internal/history"
	"github.com/Koki-Taniguchi/hive/internal/models"
)

// HistoryBudget expands the implicit default without changing the durable
// submission, whose byte-for-byte identity also governs retries.
func HistoryBudget(size int) (int, error) {
	if size == 0 {
		return history.DefaultCap, nil
	}
	if size < history.MinBytes || size > history.MaxBytes {
		return 0, errors.New("history budget must be 1024 to 64000")
	}
	return size, nil
}

var ErrAttachmentWorkspace = errors.New("create a workspace before attaching files with /mention")

// Validate checks the unmodified request without a receipt lookup or lock.
// Rules that depend on a stored thread or an agent run belong in the caller.
func (c Submission) Validate() error {
	if !c.Files.Empty() && (c.Scratch || c.Worktree) {
		return ErrAttachmentWorkspace
	}
	if !ValidKey(c.Key) || (c.Thread != "" && !ValidKey(c.Thread)) {
		return errors.New("invalid request or thread ID")
	}
	if err := c.validateWorkspace(); err != nil {
		return err
	}
	if c.WorkspaceOnly && (c.Parent == "" || c.AtTurn != "" || c.Worktree || c.Checkpoints) {
		return errors.New("reuse the current workspace only on a new conversation")
	}
	if c.Parent != "" {
		if !ValidKey(c.Parent) || c.Parent == c.Key || c.Thread != "" || c.Project != "" || c.Scratch || c.AtTurn != "" && !ValidKey(c.AtTurn) {
			return errors.New("invalid fork source")
		}
	} else if c.AtTurn != "" {
		return errors.New("--at requires a fork")
	}
	if c.Thread == "" && c.Parent == "" && !c.Scratch && !ValidProject(c.Project) {
		return errors.New("a clean absolute project directory is required")
	}
	if c.Thread != "" && c.Project != "" {
		return errors.New("the project belongs to the thread")
	}
	if c.Temporary && (c.Thread != "" || c.MCP || c.Delegate) {
		return errors.New("a temporary run requires a new conversation without tools")
	}
	if c.InitialGoalCleared && c.InitialGoal != "" {
		return errors.New("cannot set and clear the initial goal together")
	}
	if (c.InitialGoal != "" || c.InitialGoalCleared) && c.Thread != "" {
		return errors.New("an initial goal requires a new conversation")
	}
	if err := ValidateGoal(c.InitialGoal); err != nil {
		return err
	}
	if c.SkipMemory && c.IncludeMemory {
		return errors.New("--no-memory conflicts with explicit memory access")
	}
	if c.WriteMemory && (!c.MCP || !c.IncludeMemory) || c.ReadThreads && !c.MCP {
		return errors.New("tool access requires --mcp; memory writes also require --memory")
	}
	if _, err := HistoryBudget(c.HistoryBudget); err != nil {
		return err
	}
	if err := ValidatePrompt(c.Text); err != nil {
		return err
	}
	if c.ShellContext != "" {
		if err := ValidatePrompt(c.Text + c.ShellContext); err != nil {
			return err
		}
	}
	if err := c.Effort.Validate(); err != nil {
		return err
	}
	return ValidateModel(c.Model)
}

// ValidateModel permits a missing model so that the agent can choose one.
func ValidateModel(model string) error {
	if model != "" && !models.ValidID(model) {
		return errors.New("invalid model")
	}
	return nil
}

func (c Submission) validateWorkspace() error {
	if c.Thread != "" && (c.Worktree || c.Checkpoints || c.Scratch) || !c.Worktree && (c.Branch != "" || c.Base != "") {
		return errors.New("workspace options require a new thread; --branch and --base require --worktree")
	}
	if c.Scratch && (c.Worktree || c.Project != "" || c.Checkpoints) {
		return errors.New("scratch does not take a project or Git options")
	}
	for _, name := range []string{c.Branch, c.Base} {
		if len(name) > 240 || !utf8.ValidString(name) || strings.HasPrefix(name, "-") || strings.ContainsAny(name, " \r\t\n\x00") {
			return errors.New("invalid Git name")
		}
	}
	return nil
}
