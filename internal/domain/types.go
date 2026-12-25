// Package domain defines values persisted by the orchestration use cases.
package domain

import (
	"errors"
	"strings"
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

// QuotaSnapshot stores either a provider observation or one routing pause.
// Account measurements, provider stops and model reports have independent clocks.
type QuotaSnapshot struct {
	Provider string          `json:"provider"`
	Profile  string          `json:"profile"`
	At       time.Time       `json:"at"`
	Value    agent.Allowance `json:"value"`
	Pause    QuotaPause      `json:"pause,omitzero"`
}

// QuotaPause is a routing hint, independent of measured account windows.
// An inferred pause applies only to the child's exact model, including
// the default model. A provider stop can cover the whole profile.
type QuotaPause struct {
	Model    string          `json:"model,omitempty"`
	Kind     agent.LimitKind `json:"kind"`
	Until    time.Time       `json:"until"`
	Inferred bool            `json:"inferred,omitempty"`
}

func (x QuotaSnapshot) Valid() bool {
	if x.Provider == "" || x.Profile == "" || strings.ContainsRune(x.Provider+x.Profile, 0) || x.At.IsZero() {
		return false
	}
	measured := len(x.Value.Windows) > 0 || x.Value.Allowed != nil || x.Value.Resets != nil
	if x.Pause == (QuotaPause{}) {
		return measured
	}
	if measured || x.Pause.Until.IsZero() || ValidateModel(x.Pause.Model) != nil || !x.Pause.Inferred && x.Pause.Model != "" {
		return false
	}
	switch x.Pause.Kind {
	case agent.RateLimit, agent.UsageLimit:
		return true
	case agent.SpendLimit:
		return !x.Pause.Inferred
	}
	return false
}

func (x QuotaSnapshot) StorageKey() string {
	key := x.Provider + "\x00" + x.Profile
	if x.Pause.Inferred {
		return key + "\x00model\x00" + x.Pause.Model
	}
	if x.Pause.Kind != "" {
		// A short rate limit must not replace a longer usage window.
		return key + "\x00stop\x00" + string(x.Pause.Kind)
	}
	return key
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
	// GoalRevision covers both the active goal and its pending proposal.
	// An explicit clear suppresses automatic creation until a fresh start.
	GoalAuto     bool   `json:"goal_auto,omitempty"`
	GoalCleared  bool   `json:"goal_cleared,omitempty"`
	GoalProposal string `json:"goal_proposal,omitempty"`
	GoalReason   string `json:"goal_reason,omitempty"`
	Goal         string `json:"goal,omitempty"`
	GoalRevision uint64 `json:"goal_revision,omitempty"`
	// GoalDelivered is the revision sent with the latest turn, zero for none.
	// Its native session cannot be resumed once a different one applies.
	GoalDelivered     uint64            `json:"goal_delivered,omitempty"`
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

// PlannerUsage keeps advisory calls separate from the main session counters.
type PlannerUsage struct {
	Target   policy.Target `json:"target"`
	Tokens   int64         `json:"tokens"`
	Input    int64         `json:"input,omitempty"`
	Output   int64         `json:"output,omitempty"`
	Read     int64         `json:"cache_read,omitempty"`
	Write    int64         `json:"cache_write,omitempty"`
	Detailed bool          `json:"detailed,omitempty"`
}

// At identifies the conversation just before this turn.
type Turn struct {
	GoalNotice          string              `json:"goal_notice,omitempty"`
	GoalReason          string              `json:"goal_reason,omitempty"`
	GoalRevision        uint64              `json:"goal_revision,omitempty"`
	PlannerUsage        []PlannerUsage      `json:"planner_usage,omitempty"`
	Shadow              bool                `json:"shadow,omitempty"`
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
	ShellContext        string              `json:"shell_context,omitempty"` // see Submission
	RanShell            bool                `json:"ran_shell,omitempty"`
	Files               []mention.Reference `json:"files,omitempty"`
	Steers              []Steer             `json:"steers,omitempty"`
	Omitted             int                 `json:"omitted,omitempty"`
	Unsummarized        int                 `json:"unsummarized,omitempty"` // omitted after the compaction boundary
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

// UserText is everything that the user sent, for agents that read it later.
func (t Turn) UserText() string { return t.Prompt + t.ShellContext }

// WithoutVerbatim drops full commands, their output and reasoning.
func (t Turn) WithoutVerbatim() Turn {
	t.ShellContext = ""
	t.Reply.Activity = t.Reply.Activity.WithoutVerbatim()
	return t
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
	// Shadow keeps the turn aligned with the pinned goal. InitialGoal pins one
	// on a new thread; an existing thread changes it with SetGoal.
	Shadow bool `json:"shadow,omitempty"`
	// SkipAutoGoal suppresses planning for synthetic turns without changing reminders.
	SkipAutoGoal bool `json:"skip_auto_goal,omitempty"`
	// RanShell marks a turn that a "!" command started instead of a request.
	RanShell bool `json:"ran_shell,omitempty"`
	// Temporary marks a new thread that only carries one result to its client.
	// It starts archived, and its run ends when that client disconnects.
	Temporary          bool              `json:"temporary,omitempty"`
	InitialGoalCleared bool              `json:"initial_goal_cleared,omitempty"`
	InitialGoal        string            `json:"initial_goal,omitempty"`
	Plan               bool              `json:"plan,omitempty"`
	ExpectedPermission policy.Permission `json:"expected_permission,omitempty"`
	Permission         policy.Permission `json:"permission_mode,omitempty"`
	Effort             policy.Effort     `json:"effort,omitempty"`
	Delegate           bool              `json:"delegate,omitempty"`
	AutoDelegate       bool              `json:"auto_delegate,omitempty"`
	DelegateTargets    string            `json:"delegate_targets,omitempty"`
	TeamGuide          string            `json:"team_guide,omitempty"`
	RoleInstructions   string            `json:"role_instructions,omitempty"`
	ReadOnly           bool              `json:"read_only,omitempty"`
	WorkspaceOnly      bool              `json:"workspace_only,omitempty"`
	Parent             string            `json:"parent,omitempty"`
	AtTurn             string            `json:"at_turn,omitempty"`
	Worktree           bool              `json:"worktree,omitempty"`
	Branch             string            `json:"branch,omitempty"`
	Base               string            `json:"base,omitempty"`
	CopyOf             string            `json:"-"` // directory whose current files a new worktree starts with; removed after the turn, never set by a client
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
	ShellContext       string            `json:"shell_context,omitempty"` // data after the text that remote clients never see: redacted output of local commands, or a conversation to summarize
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
