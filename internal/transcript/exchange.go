package transcript

import (
	"strings"
	"time"
)

// Exchange groups contiguous text, without assigning hive keys or state.
type Exchange struct {
	Prompt, Reply  string
	Started, Ended time.Time
	Answered       bool
}

// Exchanges consumes each selected message once. A retained opening can
// precede a gap, so never attach a later reply across that boundary.
func (s Selection) Exchanges(now time.Time) []Exchange {
	var out []Exchange
	var reply strings.Builder
	for i, m := range s.Messages {
		at := m.At
		if at.IsZero() || at.After(now) {
			at = now
		}
		if i == 0 || m.User || i == 1 && s.gapAfterOpening {
			out = append(out, Exchange{Started: at, Ended: at})
			reply.Reset()
		}
		current := &out[len(out)-1]
		if m.User {
			current.Prompt = m.Text
			continue
		}
		if current.Answered {
			reply.WriteString("\n\n")
		}
		reply.WriteString(m.Text)
		current.Answered = true
		current.Reply = reply.String()
		if at.After(current.Ended) {
			current.Ended = at
		}
	}
	return out
}
