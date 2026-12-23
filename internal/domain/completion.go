package domain

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/catalog"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

// WithResult classifies the outcome, including errors wrapped by a driver.
// An ephemeral attempt never contributes a provider resume token.
func (t Turn) WithResult(reply agent.Result, err error, ephemeral bool) Turn {
	if ephemeral {
		reply.Session = ""
	}
	t.Reply = reply
	t.Status, t.Failure = Completed, ""
	if err != nil {
		t.Status, t.Failure = Failed, err.Error()
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			t.Status = Interrupted
		}
	}
	return t
}

// Completion contains the two records which must advance atomically.
type Completion struct {
	Thread Thread
	Turn   Turn
}

// Finished excludes unknown or missing values from completed results.
func (s Status) Finished() bool {
	switch s {
	case Completed, Failed, Interrupted:
		return true
	}
	return false
}

// OwnsTurn compares the immutable parts of a live reservation. A continuation
// in a different checkout, provider profile or permission mode cannot present
// or close this turn, even with the same request ID.
func (th Thread) OwnsTurn(t Turn) bool {
	return t.Key != "" && th.Active == t.Key && th.ID == t.At.Thread &&
		th.Epoch == t.At.Epoch && th.Head == t.At.Head+1 &&
		th.Project == t.At.Project && th.Workspace.Directory == t.At.Directory &&
		th.Target == t.At.Target && th.Permission == t.At.Permission && th.Plan == t.Plan && th.Prefix == t.At.Prefix
}

// Finish evaluates the reservation against the current thread snapshot.
// Do not change the caller's input if a later write is rolled back.
func (th Thread) Finish(t Turn, now time.Time) (Completion, error) {
	if !th.OwnsTurn(t) || !t.Status.Finished() {
		return Completion{}, ErrStale
	}
	t.Steers = slices.Clone(t.Steers)
	for i, step := range t.Steers {
		if step.Delivery == agent.Pending {
			t.Steers[i].Delivery = agent.Unknown
		}
	}
	t.GrantHash = ""
	t.Ended = now.UTC()
	th.Active = ""
	th.Permission = t.NextPermission()
	th.LimitedBy = ""
	if t.Status == Failed && t.Reply.Usage.Limit != nil {
		th.LimitedBy = t.Key
	} else {
		t.Reply.Usage.Limit = nil
	}
	if th.Workspace.Base == "HEAD" && t.Before.Head != "" {
		th.Workspace.Base = t.Before.Head
	}
	// Only a temporary run can be archived while it is live.
	if th.Layout.Section != catalog.Archived {
		th.Layout = th.Layout.Wake()
	}
	th.Updated = t.Ended
	return Completion{Thread: th, Turn: t}, nil
}

func (c Completion) Session() (policy.Session, bool) {
	t := c.Turn
	if t.Status != Completed || t.Reply.Session == "" {
		return policy.Session{}, false
	}
	at := t.At
	at.Head = c.Thread.Head
	usage := t.Reply.Usage
	s := policy.Session{ID: t.Reply.Session, At: at, Window: usage.Window()}
	if usage.Context != nil {
		s.Used = int(min(int64(s.Window), max(*usage.Context, 0)))
	}
	return s, true
}
