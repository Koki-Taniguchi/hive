// Package domain defines values persisted by the orchestration use cases.
package domain

import (
	"errors"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/catalog"
	"github.com/Koki-Taniguchi/hive/internal/mention"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

var (
	ErrBusy      = errors.New("thread already has a running turn")
	ErrConflict  = errors.New("request ID already used for different input")
	ErrStale     = errors.New("turn no longer owns this thread")
	ErrMissing   = errors.New("thread not found")
	ErrDuplicate = errors.New("receipt already exists")
)

// QuotaSnapshot contains no account identifiers from vendor responses. The
// profile fingerprint scopes it independently of conversations and models.
type QuotaSnapshot struct {
	Provider string          `json:"provider"`
	Profile  string          `json:"profile"`
	At       time.Time       `json:"at"`
	Value    agent.Allowance `json:"value"`
}

// ImportState is a content checkpoint. It is never a native resume token.
// Head and Epoch detect when the local conversation has advanced separately.
type ImportState struct {
	Provider string `json:"provider"`
	Read     int    `json:"read"`
	Digest   string `json:"digest"`
	Omitted  int    `json:"omitted,omitempty"`
	Head     uint64 `json:"head"`
	Epoch    uint64 `json:"epoch"`
}

type Thread struct {
	LimitedBy         string            `json:"limited_by,omitempty"`
	Plan              bool              `json:"plan,omitempty"`
	CompactedThrough  string            `json:"compacted_through,omitempty"`
	CompactionSummary string            `json:"compaction_summary,omitempty"`
	Permission        policy.Permission `json:"permission_mode,omitempty"`
	Import            ImportState       `json:"import,omitzero"`
	DelegatedBy       string            `json:"delegated_by,omitempty"`
	Parent            string            `json:"parent,omitempty"`
	Prefix            string            `json:"prefix,omitempty"`
	Workspace         Workspace         `json:"workspace,omitzero"`
	ID                string            `json:"id"`
	Title             string            `json:"title,omitempty"`
	Layout            catalog.Layout    `json:"layout,omitzero"`
	Project           string            `json:"project"`
	Target            policy.Target     `json:"target"`
	Epoch             uint64            `json:"epoch"`
	Head              uint64            `json:"head"`
	Active            string            `json:"active,omitempty"`
	Updated           time.Time         `json:"updated"`
}

func (t Thread) Anchor(target policy.Target, memory uint64) policy.Anchor {
	return policy.Anchor{Thread: t.ID, Prefix: t.Prefix, Project: t.Project, Directory: t.Workspace.Directory, Epoch: t.Epoch, Head: t.Head, Target: target, Memory: memory}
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
	Plan                bool                `json:"plan,omitempty"`
	Compacted           int                 `json:"compacted,omitempty"`
	UserInstructions    bool                `json:"user_instructions,omitempty"`
	ProjectInstructions bool                `json:"project_instructions,omitempty"`
	SettingsWarning     bool                `json:"settings_warning,omitempty"`
	Queued              bool                `json:"queued,omitempty"`
	ToolWarning         string              `json:"tool_warning,omitempty"`
	MemoryNote          string              `json:"memory_note,omitempty"`
	MemorySkipped       bool                `json:"memory_skipped,omitempty"`
	Before              Snapshot            `json:"before,omitzero"`
	After               Snapshot            `json:"after,omitzero"`
	CaptureError        string              `json:"capture_error,omitempty"`
	GrantHash           string              `json:"grant_hash,omitempty"`
	Key                 string              `json:"key"`
	At                  policy.Anchor       `json:"at"`
	Route               policy.Route        `json:"route"`
	Prompt              string              `json:"prompt"`
	Files               []mention.Reference `json:"files,omitempty"`
	Steers              []Steer             `json:"steers,omitempty"`
	Omitted             int                 `json:"omitted,omitempty"`
	Excerpt             bool                `json:"excerpt,omitempty"`
	DeferredNotes       int                 `json:"deferred_notes,omitempty"`
	Started             time.Time           `json:"started"`
	Ended               time.Time           `json:"ended,omitzero"`
	Status              Status              `json:"status"`
	Reply               agent.Result        `json:"reply"`
	Failure             string              `json:"failure,omitempty"`
}

// MatchesRequest verifies both parts of a lookup, including a stale row
// from another request in the same thread. Empty identities are never valid.
func (t Turn) MatchesRequest(thread, key string) bool {
	return thread != "" && key != "" && t.At.Thread == thread && t.Key == key
}

// NextPermission excludes a one-off bypass, a rejected negotiation and
// any turn that ran without an interactive owner's current selection.
func (t Turn) NextPermission() policy.Permission {
	if t.Status != Completed || t.Queued || t.At.Permission == policy.Bypass {
		return ""
	}
	return t.At.Permission
}

// Steer keys are scoped to the running turn. Pending is durably recorded
// before writing to the provider, and becomes unknown after a crash.
type Steer struct {
	Key      string         `json:"key"`
	Text     string         `json:"text"`
	Delivery agent.Delivery `json:"delivery"`
	At       time.Time      `json:"at"`
}

// Submission contains the original client input, before history or credentials
// are resolved. A queued submission always names an existing thread.
type Submission struct {
	Plan               bool              `json:"plan,omitempty"`
	ExpectedPermission policy.Permission `json:"expected_permission,omitempty"`
	Permission         policy.Permission `json:"permission_mode,omitempty"`
	Effort             policy.Effort     `json:"effort,omitempty"`
	Delegate           bool              `json:"delegate,omitempty"`
	AutoDelegate       bool              `json:"auto_delegate,omitempty"`
	DelegateTargets    string            `json:"delegate_targets,omitempty"`
	TeamGuide          string            `json:"team_guide,omitempty"`
	WorkspaceOnly      bool              `json:"workspace_only,omitempty"`
	Parent             string            `json:"parent,omitempty"`
	AtTurn             string            `json:"at_turn,omitempty"`
	Worktree           bool              `json:"worktree,omitempty"`
	Branch             string            `json:"branch,omitempty"`
	Base               string            `json:"base,omitempty"`
	Scratch            bool              `json:"scratch,omitempty"`
	Checkpoints        bool              `json:"checkpoints,omitempty"`
	Key                string            `json:"key"`
	Thread             string            `json:"thread,omitempty"`
	Project            string            `json:"project,omitempty"`
	Provider           string            `json:"provider,omitempty"`
	Model              string            `json:"model,omitempty"`
	Text               string            `json:"text"`
	IncludeMemory      bool              `json:"include_memory,omitempty"`
	SkipMemory         bool              `json:"skip_memory,omitempty"`
	IncludeGlobal      bool              `json:"include_global,omitempty"`
	MCP                bool              `json:"mcp,omitempty"`
	WriteMemory        bool              `json:"write_memory,omitempty"`
	ReadThreads        bool              `json:"read_threads,omitempty"`
	ForceHandoff       bool              `json:"force_handoff,omitempty"`
	HistoryBudget      int               `json:"history_budget,omitempty"`
	Files              mention.Batch     `json:"files,omitzero"`
}

type Receipt struct {
	ComparisonBase string `json:"comparison_base,omitempty"`
	Key            string `json:"key"`
	Fingerprint    string `json:"fingerprint"`
	Thread         string `json:"thread"`
	Canceled       bool   `json:"canceled,omitempty"`
}

// Effect reserves the right to submit exactly one attempt. An abandoned
// reservation is retired as interrupted, never automatically dispatched.
type Effect struct {
	Thread string `json:"thread"`
	Key    string `json:"key"`
}
