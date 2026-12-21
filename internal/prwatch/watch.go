package prwatch

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	DefaultPollInterval = 2 * time.Minute
	MaxCommentOnlyWakes = 10
	MaxReadFailures     = 8
)

// Stop reasons besides the final PR state ("merged" or "closed").
const (
	StopThreadInactive  = "thread_inactive"
	StopMaxCommentWakes = "max_comment_wakes"
	StopMaxReadFailures = "max_read_failures"
)

var (
	ErrSubagent  = errors.New("subagents cannot watch pull requests; the parent thread watches them")
	ErrHeadMoved = errors.New("the pull request head changed since it was last read; read it again before merging")
)

type CheckState string

const (
	CheckPending   CheckState = "pending"
	CheckSuccess   CheckState = "success"
	CheckFailure   CheckState = "failure"
	CheckError     CheckState = "error"
	CheckCancelled CheckState = "cancelled"
)

type Check struct {
	Name     string
	State    CheckState
	Required bool
	URL      string
}

type Comment struct {
	ID          string
	Author      string
	Body        string
	CreatedAt   time.Time
	IsReview    bool
	ReviewState string
	Inline      bool
}

type MergeQueueState string

const (
	MergeQueueNone    MergeQueueState = "none"
	MergeQueueQueued  MergeQueueState = "queued"
	MergeQueueMerged  MergeQueueState = "merged"
	MergeQueueEjected MergeQueueState = "ejected"
)

type PRState string

const (
	StateOpen   PRState = "open"
	StateClosed PRState = "closed"
	StateMerged PRState = "merged"
)

// Snapshot is one successful read of a pull request.
type Snapshot struct {
	Ref            PRRef
	State          PRState
	HeadSHA        string
	BaseBranch     string
	HeadBranch     string
	Title          string
	Draft          bool
	Mergeable      bool
	HasConflicts   bool
	Checks         []Check
	Comments       []Comment
	ReviewDecision string
	Incomplete     bool
	MergeQueue     MergeQueueState
	FetchedAt      time.Time
}

// Watch is a value. Evaluate and RecordReadFailure return a new one.
type Watch struct {
	ID               string
	ThreadID         string
	Project          string
	Ref              PRRef
	Active           bool
	StopReason       string
	LastHeadSHA      string
	LastSnapshot     *Snapshot
	SeenCommentIDs   []string
	CommentOnlyWakes int
	ReadFailures     int
	SelfAuthor       string
	CreatedAt        time.Time
	UpdatedAt        time.Time
	LastCheckedAt    time.Time
	Repair           Repair `json:",omitzero"`
	Revision         uint64 `json:",omitempty"`
}

type TriggerKind string

const (
	TriggerChecksFailed         TriggerKind = "checks_failed"
	TriggerRequiredChecksPassed TriggerKind = "required_checks_passed"
	TriggerComment              TriggerKind = "comment"
	TriggerReview               TriggerKind = "review"
	TriggerConflict             TriggerKind = "conflict"
	TriggerMergeQueueEjected    TriggerKind = "merge_queue_ejected"
	TriggerMerged               TriggerKind = "merged"
	TriggerClosed               TriggerKind = "closed"
)

// Event describes one reason to wake. Summary is fixed text from this
// package. Details come from the host and are untrusted.
type Event struct {
	Kind    TriggerKind
	Summary string
	Details []string
}

// CanWatch enforces SUB-06.
func CanWatch(isSubagent bool) error {
	if isSubagent {
		return ErrSubagent
	}
	return nil
}

func (w Watch) Validate() error {
	if w.ID == "" || w.ThreadID == "" {
		return errors.New("PR watch requires an ID and a thread")
	}
	if w.Ref.Host == "" || w.Ref.Owner == "" || w.Ref.Repo == "" || w.Ref.Number <= 0 {
		return errors.New("PR watch requires a host, an owner, a repository and a positive PR number")
	}
	if w.CommentOnlyWakes < 0 || w.ReadFailures < 0 {
		return errors.New("PR watch counters must not be negative")
	}
	return w.Repair.Validate()
}

// Evaluate compares a successful read with the previous one. The first read
// establishes a baseline. Explicit repair watches also pick up outstanding
// failures and requested changes. stopReason is set only when this call stops the watch.
// An inactive watch is returned unchanged.
func Evaluate(w Watch, snap Snapshot, threadStoppedOrSettled bool, now time.Time) (next Watch, events []Event, wake bool, stopReason string) {
	if !w.Active {
		return w, nil, false, ""
	}
	next = w
	next.UpdatedAt, next.LastCheckedAt = now, now
	if threadStoppedOrSettled {
		return stop(next, StopThreadInactive), nil, false, StopThreadInactive
	}
	events, next.SeenCommentIDs = changes(w, snap)
	s := snap
	s.Checks, s.Comments = slices.Clone(snap.Checks), slices.Clone(snap.Comments)
	next.LastSnapshot, next.LastHeadSHA, next.ReadFailures = &s, snap.HeadSHA, 0
	wake = len(events) > 0
	if wake && commentOnly(events) {
		next.CommentOnlyWakes++
	} else if wake {
		next.CommentOnlyWakes = 0
	}
	switch {
	case snap.State == StateMerged || snap.State == StateClosed:
		stopReason = string(snap.State)
	case next.CommentOnlyWakes >= MaxCommentOnlyWakes:
		stopReason = StopMaxCommentWakes
	default:
		return next, events, wake, ""
	}
	return stop(next, stopReason), events, wake, stopReason
}

func stop(w Watch, reason string) Watch {
	w.Active, w.StopReason = false, reason
	return w
}

func changes(w Watch, snap Snapshot) (events []Event, seen []string) {
	prev := w.LastSnapshot
	seen = slices.Clone(w.SeenCommentIDs)
	var comments, reviews []string
	for _, c := range snap.Comments {
		if slices.Contains(seen, c.ID) {
			continue
		}
		seen = append(seen, c.ID)
		switch {
		case c.Author == w.SelfAuthor:
		case c.IsReview:
			reviews = append(reviews, fmt.Sprintf("%s (%s): %s", c.Author, c.ReviewState, c.Body))
		default:
			comments = append(comments, c.Author+": "+c.Body)
		}
	}
	// Evaluate stops the watch on a merged or closed read, so this fires once.
	switch snap.State {
	case StateMerged:
		events = append(events, Event{Kind: TriggerMerged, Summary: "The pull request was merged. Watching stopped."})
	case StateClosed:
		events = append(events, Event{Kind: TriggerClosed, Summary: "The pull request was closed without merging. Watching stopped."})
	}
	if prev == nil && (!w.Repair.Enabled() || snap.State != StateOpen) {
		return events, seen
	}
	// Checks of a new head are new even if a check of the same name failed before.
	sameHead := prev != nil && prev.HeadSHA == snap.HeadSHA
	var failed []string
	for _, c := range snap.Checks {
		if failing(c) && !(sameHead && slices.ContainsFunc(prev.Checks, func(p Check) bool { return p.Name == c.Name && failing(p) })) {
			failed = append(failed, strings.TrimSpace(c.Name+" "+c.URL))
		}
	}
	if len(failed) > 0 {
		events = append(events, Event{Kind: TriggerChecksFailed, Summary: fmt.Sprintf("Checks failed (%d):", len(failed)), Details: failed})
	}
	if prev == nil {
		if details := reviewFeedback(w, snap); len(details) != 0 {
			events = append(events, Event{Kind: TriggerReview, Summary: "Outstanding review feedback", Details: details})
		}
		return events, seen
	}
	if requiredPassed(snap.Checks) && !(sameHead && requiredPassed(prev.Checks)) {
		events = append(events, Event{Kind: TriggerRequiredChecksPassed, Summary: "All required checks passed."})
	}
	if snap.HasConflicts && !prev.HasConflicts {
		events = append(events, Event{Kind: TriggerConflict, Summary: "The pull request now conflicts with its base branch."})
	}
	if snap.MergeQueue == MergeQueueEjected && prev.MergeQueue != MergeQueueEjected {
		events = append(events, Event{Kind: TriggerMergeQueueEjected, Summary: "The pull request was removed from the merge queue."})
	}
	if len(reviews) > 0 {
		events = append(events, Event{Kind: TriggerReview, Summary: fmt.Sprintf("New reviews from others (%d):", len(reviews)), Details: reviews})
	}
	if len(comments) > 0 {
		events = append(events, Event{Kind: TriggerComment, Summary: fmt.Sprintf("New comments from others (%d):", len(comments)), Details: comments})
	}
	return events, seen
}

// A cancelled check is usually superseded by a newer run, so it does not wake.
func failing(c Check) bool {
	return c.State == CheckFailure || c.State == CheckError
}

// requiredPassed needs at least one required check.
func requiredPassed(checks []Check) bool {
	required := 0
	for _, c := range checks {
		if !c.Required {
			continue
		}
		if c.State != CheckSuccess {
			return false
		}
		required++
	}
	return required > 0
}

func commentOnly(events []Event) bool {
	return !slices.ContainsFunc(events, func(e Event) bool { return e.Kind != TriggerComment && e.Kind != TriggerReview })
}

// RecordReadFailure counts a failed read. stopped is true only when this
// call stops the watch. An inactive watch is returned unchanged.
func RecordReadFailure(w Watch, now time.Time) (next Watch, stopped bool, stopReason string) {
	if !w.Active {
		return w, false, ""
	}
	next = w
	next.ReadFailures++
	next.UpdatedAt, next.LastCheckedAt = now, now
	if next.ReadFailures < MaxReadFailures {
		return next, false, ""
	}
	return stop(next, StopMaxReadFailures), true, StopMaxReadFailures
}

// CheckMergeHead refuses a merge unless the head is the one last read (SCM-10).
func CheckMergeHead(lastReadSHA, currentHeadSHA string) error {
	if lastReadSHA == "" || lastReadSHA != currentHeadSHA {
		return ErrHeadMoved
	}
	return nil
}
