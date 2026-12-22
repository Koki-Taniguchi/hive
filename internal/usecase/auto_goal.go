package usecase

import (
	"context"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/guardian"
)

func safeGoalPrompt(text string) bool {
	return guardian.SanitizeText(text) == text && !domain.ContainsSecret(text)
}

// Keep only the billable counters, by value. The planner's session, limits
// and context window never belong to the user's provider session.
func (draft goalDraft) recordUsage(turn *domain.Turn) {
	for _, attempt := range draft.Calls {
		if call := plannerCounters(attempt); call.Target.Provider != "" {
			turn.PlannerUsage = append(turn.PlannerUsage, call)
		}
	}
}

func plannerCounters(attempt plannerCall) domain.PlannerUsage {
	u, target := attempt.Usage, attempt.Target
	if u.Model != "" && domain.ValidateModel(u.Model) == nil && !domain.ContainsSecret(u.Model) {
		target.Model = u.Model
	}
	if target.Provider == "" || domain.ValidateGoal(target.Provider) != nil || domain.ValidateGoal(target.Profile) != nil || domain.ValidateGoal(target.Model) != nil {
		return domain.PlannerUsage{}
	}
	if u.Tokens == nil && u.Breakdown != nil {
		u.Tokens = u.Breakdown.Total()
	}
	if u.Tokens == nil || *u.Tokens < 0 {
		return domain.PlannerUsage{}
	}
	call := domain.PlannerUsage{Target: target, Tokens: *u.Tokens}
	if b := u.Breakdown; b != nil {
		call.Input, call.Output, call.Read, call.Write, call.Detailed = b.Input, b.Output, b.Read, b.Write, true
	}
	return call
}

func applyDraft(thread *domain.Thread, turn *domain.Turn, draft goalDraft) bool {
	if !thread.ApplyGoalDraft(draft.Goal, draft.Reason) {
		return false
	}
	turn.GoalNotice = thread.Goal
	if thread.GoalProposal != "" {
		turn.GoalNotice = thread.GoalProposal
	}
	turn.GoalReason, turn.GoalRevision = thread.GoalReason, thread.GoalRevision
	return true
}

// Admission has already sized and authorized the main request. Publish the
// new goal for live checklist checks without changing that request.
func (s *Service) prepareGoal(ctx context.Context, d *dispatch, h agent.Hooks, turn *domain.Turn) error {
	if d.planner == nil || ctx.Err() != nil {
		return ctx.Err()
	}
	before := d.before
	before.Target = turn.At.Target
	draft := d.planner(ctx, d.settings, before, turn.Prompt)
	draft.recordUsage(turn)
	if draft.Goal == "" && len(turn.PlannerUsage) == 0 {
		return nil
	}
	var updated domain.Thread
	record := *turn
	err := s.Tx.RunWritable(ctx, func(w tx.WritableTx) error {
		current, ok, err := s.Threads.Thread(ctx, w, turn.At.Thread)
		if err != nil {
			return err
		}
		if !ok || !current.OwnsTurn(*turn) {
			return domain.ErrStale
		}
		if current.GoalRevision != before.GoalRevision {
			return domain.ErrGoalChanged
		}
		if applyDraft(&current, &record, draft) {
			updated = current
			if err := s.Threads.SaveThread(ctx, w, current); err != nil {
				return err
			}
		}
		return s.Conversation.SaveTurn(ctx, w, record)
	})
	if err != nil {
		return err
	}
	*turn = record
	if turn.GoalNotice != "" {
		d.before = updated
		if h.Goal != nil {
			h.Goal(turn.GoalNotice, turn.GoalReason, turn.GoalRevision)
		}
	}
	return nil
}

// invoke joins steering acknowledgements before this runs. Combine only
// delivered instructions, in order, into at most one more planner call.
func (d *dispatch) steerGoal(ctx context.Context, turn *domain.Turn) goalDraft {
	if d.planner == nil || ctx.Err() != nil || d.before.Goal == "" || d.before.GoalProposal != "" {
		return goalDraft{}
	}
	var delivered []string
	for _, step := range turn.Steers {
		if step.Delivery == agent.Accepted || step.Delivery == agent.Queued {
			delivered = append(delivered, step.Text)
		}
	}
	prompt := strings.Join(delivered, "\n")
	if prompt == "" || !safeGoalPrompt(prompt) {
		return goalDraft{}
	}
	before := d.before
	before.Target = turn.At.Target
	draft := d.planner(ctx, d.settings, before, prompt)
	draft.recordUsage(turn)
	return draft
}
