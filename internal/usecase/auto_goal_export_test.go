package usecase

import (
	"context"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
)

// Test the journal contract independently of the planner provider's wire format.
type DraftForTest = goalDraft
type PlannerCallForTest = plannerCall

func (s *Service) SendWithPlanner(ctx context.Context, c Submit, h agent.Hooks, planner func(context.Context, domain.Settings, domain.Thread, string) DraftForTest) (Outcome, error) {
	return s.execute(ctx, c, h, dispatch{planner: planner})
}
