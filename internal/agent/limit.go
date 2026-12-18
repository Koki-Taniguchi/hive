package agent

import "time"

// A StopLimit is attached to a failed turn. Current account readings can
// change later without rewriting why this particular attempt stopped.
type StopLimit struct {
	Kind    LimitKind     `json:"kind"`
	Windows []LimitWindow `json:"windows,omitempty"`
}

type LimitWindow struct {
	Name     string     `json:"name"`
	ResetsAt *time.Time `json:"resets_at,omitempty"`
}

type LimitKind string

const (
	UsageLimit    LimitKind = "usage_limit"
	RateLimit     LimitKind = "rate_limit"
	SpendLimit    LimitKind = "spend_limit"
	SessionBudget LimitKind = "session_budget"
)

// Do not persist provider error text. It can contain account information,
// diagnostics or arbitrary excerpts from a request.
func (l *StopLimit) Error() string {
	switch l.Kind {
	case RateLimit:
		return "usage limit reached (rate limit)"
	case SpendLimit:
		return "usage limit reached (spend limit)"
	case SessionBudget:
		return "usage limit reached (session budget)"
	default:
		return "usage limit reached"
	}
}

// Reset is known only when all reported exhausted windows have a deadline.
// Earlier resets can leave a second window exhausted.
func (l *StopLimit) Reset() (time.Time, bool) {
	var end time.Time
	if l == nil || len(l.Windows) == 0 {
		return end, false
	}
	for _, w := range l.Windows {
		if w.ResetsAt == nil || w.ResetsAt.IsZero() {
			return time.Time{}, false
		}
		if w.ResetsAt.After(end) {
			end = *w.ResetsAt
		}
	}
	return end.UTC(), true
}
