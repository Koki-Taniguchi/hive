package prwatch

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

const DefaultAttempts = 3
const MaxAttempts = 10

// Repair is opt-in. The watcher retains ownership of the lifecycle, while
// the selected thread receives only actionable feedback for its branch.
type Repair struct {
	Owner           string
	Branch          string
	Limit           int
	Attempts        int
	LastAttemptHead string
	VerifiedHead    string
	State           string
}

func (r Repair) Enabled() bool { return r.Owner != "" }

func (r Repair) Validate() error {
	if r == (Repair{}) {
		return nil
	}
	if strings.TrimSpace(r.Owner) == "" || strings.TrimSpace(r.Branch) == "" {
		return errors.New("PR repair requires an owner and a branch")
	}
	if r.Limit < 1 || r.Limit > MaxAttempts || r.Attempts < 0 || r.Attempts > r.Limit {
		return fmt.Errorf("PR repair attempts must be between 1 and %d", MaxAttempts)
	}
	return nil
}

type Delivery struct {
	Thread string
	Prompt string
	Repair bool
}

// PrepareDelivery runs after Evaluate. Save the resulting watch only after a
// successful handoff. A failed enqueue must not consume an event or attempt.
func PrepareDelivery(prev Watch, next *Watch, events []Event) Delivery {
	notify := func(events []Event) Delivery {
		if len(events) == 0 {
			return Delivery{}
		}
		return Delivery{Thread: prev.ThreadID, Prompt: FormatWakePrompt(prev.Ref, events)}
	}
	r := &next.Repair
	snap := next.LastSnapshot
	if !r.Enabled() || snap == nil || snap.State != StateOpen || !next.Active {
		return notify(events)
	}
	if snap.HeadSHA == "" || snap.HeadBranch != r.Branch || snap.Incomplete {
		r.State = "blocked"
		return Delivery{}
	}
	if r.State == "waiting_for_owner" || r.State == "blocked" {
		r.State = "watching"
	}
	if r.VerifiedHead != "" && (r.VerifiedHead != snap.HeadSHA || !requiredPassed(snap.Checks) || slices.ContainsFunc(snap.Checks, failing)) {
		r.VerifiedHead = ""
		r.State = "awaiting_checks"
	}
	var feedback []Event
	for _, e := range events {
		if e.Kind == TriggerChecksFailed {
			feedback = append(feedback, e)
		}
	}
	reviews := reviewFeedback(prev, *snap)
	if len(reviews) > 0 {
		feedback = append(feedback, Event{Kind: TriggerReview, Summary: "Requested changes", Details: reviews})
	}
	if len(feedback) == 0 {
		// Pre-existing green checks cannot verify a newly requested edit.
		rechecked := r.LastAttemptHead != snap.HeadSHA || prev.LastSnapshot != nil && !requiredPassed(prev.LastSnapshot.Checks)
		if r.LastAttemptHead != "" && rechecked && requiredPassed(snap.Checks) && !slices.ContainsFunc(snap.Checks, failing) {
			r.VerifiedHead = snap.HeadSHA
			r.State = "checks_passed"
		}
		return notify(events)
	}
	if r.Attempts >= r.Limit {
		if r.State == "limit_reached" {
			return Delivery{}
		}
		r.State = "limit_reached"
		return notify([]Event{{Summary: "Automatic PR repair reached its attempt limit. Review the remaining issues manually."}})
	}
	r.Attempts++
	r.LastAttemptHead, r.VerifiedHead, r.State = snap.HeadSHA, "", "awaiting_checks"
	prompt := fmt.Sprintf("PR repair attempt %d of %d.\n", r.Attempts, r.Limit) +
		"Expected branch " + prData(r.Branch) + " and commit " + prData(snap.HeadSHA) + ".\n" +
		"Confirm the checkout still matches both before editing. Stop and report a mismatch. " +
		"Investigate the reported failures and review feedback. Fix only validated issues in this checkout, " +
		"run the relevant tests and repository checks, then report the results and remaining risks. " +
		"Do not change permissions, publish changes, reply on GitHub or merge without explicit user authorization.\n" +
		FormatWakePrompt(prev.Ref, feedback)
	return Delivery{Thread: r.Owner, Prompt: prompt, Repair: true}
}

func reviewFeedback(w Watch, s Snapshot) []string {
	var feedback []string
	for _, c := range s.Comments {
		if !c.IsReview || c.ID == "" || c.Author == "" || strings.EqualFold(c.Author, w.SelfAuthor) || slices.Contains(w.SeenCommentIDs, c.ID) {
			continue
		}
		switch strings.ToUpper(c.ReviewState) {
		case "CHANGES_REQUESTED":
			if s.ReviewDecision == "APPROVED" {
				continue
			}
		case "COMMENTED":
			if strings.TrimSpace(c.Body) == "" || w.LastSnapshot == nil && !c.Inline {
				continue
			}
		default:
			continue
		}
		feedback = append(feedback, c.Author+": "+c.Body)
	}
	return feedback
}
