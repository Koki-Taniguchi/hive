package domain_test

import (
	"fmt"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/leanstep"
)

// goalEvent is GoalEvent of spec/HiveSpec.lean with one field set, goal is
// Goal. A text is its number, and nil stands for none.
type (
	goalEvent struct {
		Draft   *draft   `json:"draft,omitempty"`
		Resolve *resolve `json:"resolve,omitempty"`
		Pin     *pin     `json:"pin,omitempty"`
	}
	draft struct {
		Text   *int `json:"text"`
		Reason bool `json:"reason"`
	}
	resolve struct {
		Accept   bool   `json:"accept"`
		Expected uint64 `json:"expected"`
	}
	pin struct {
		Text *int `json:"text"`
	}
	goal struct {
		Text     *int   `json:"text"`
		Auto     bool   `json:"auto"`
		Cleared  bool   `json:"cleared"`
		Proposal *int   `json:"proposal"`
		Revision uint64 `json:"revision"`
	}
)

var _ = leanstep.NotCompared("they do not change the goal", domain.Thread.Anchor, domain.Thread.Dir,
	(*domain.Thread).Finish, domain.Thread.OwnsTurn, domain.Thread.ShadowGoal)

func TestGoal(t *testing.T) {
	events := []any{"drop"}
	for _, text := range []*int{nil, new(1), new(2)} {
		events = append(events, goalEvent{Pin: &pin{text}}, goalEvent{Draft: &draft{text, false}}, goalEvent{Draft: &draft{text, true}})
	}
	for expected := range uint64(3) {
		events = append(events, goalEvent{Resolve: &resolve{true, expected + 1}}, goalEvent{Resolve: &resolve{false, expected + 1}})
	}
	leanstep.All(t, leanstep.Start(t, "goal"), 4, events, replayGoal)
}

func replayGoal(events []any) (out []goal, err error) {
	var s domain.Thread
	for _, event := range events {
		switch e, _ := event.(goalEvent); {
		case e.Draft != nil:
			reason := ""
			if e.Draft.Reason {
				reason = "The scope changed"
			}
			s.ApplyGoalDraft(goalText(e.Draft.Text), reason)
		case e.Resolve != nil:
			// An answer that is late changes nothing, which the goal shows.
			_ = s.ResolveGoal(e.Resolve.Accept, e.Resolve.Expected)
		case e.Pin != nil:
			s.PinGoal(goalText(e.Pin.Text))
		default:
			s.DropGoal()
		}
		out = append(out, goal{goalNumber(s.Goal), s.GoalAuto, s.GoalCleared, goalNumber(s.GoalProposal), s.GoalRevision})
	}
	return out, nil
}

func goalText(n *int) string {
	if n == nil {
		return ""
	}
	return fmt.Sprint("Goal number ", *n)
}

func goalNumber(text string) *int {
	var n int
	if _, err := fmt.Sscanf(text, "Goal number %d", &n); err != nil {
		return nil
	}
	return &n
}
