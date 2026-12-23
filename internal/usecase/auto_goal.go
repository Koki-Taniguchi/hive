package usecase

import (
	"context"
	"slices"
	"strings"
	"sync"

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
	if usage := draft.usage(); len(usage) > 0 {
		turn.PlannerUsage = append(slices.Clip(turn.PlannerUsage), usage...)
	}
}

func (draft goalDraft) usage() []domain.PlannerUsage {
	var out []domain.PlannerUsage
	for _, attempt := range draft.Calls {
		if call := plannerCounters(attempt); call.Target.Provider != "" {
			out = append(out, call)
		}
	}
	return out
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

func serializeTurnHooks(h agent.Hooks, ioGate sync.Locker) agent.Hooks {
	h = serializeHooks(h, ioGate)
	if goal := h.Goal; goal != nil {
		h.Goal = func(notice, reason string, revision uint64) {
			ioGate.Lock()
			defer ioGate.Unlock()
			goal(notice, reason, revision)
		}
	}
	return h
}

// goalRun coordinates the asynchronous opening and early-steering planners for
// one turn. mu guards the mutable turn snapshot, live goal state, and early
// steer launch state; planner model calls never hold mu.
type goalRun struct {
	s    *Service
	d    *dispatch
	turn *domain.Turn

	mu             sync.Mutex
	thread         domain.Thread
	openingDone    bool
	openingCh      chan struct{}
	runDone        bool
	earlyStarted   bool
	earlyDelivered []string
	earlyDraft     goalDraft
	earlyCh        chan struct{}
	earlyCancel    context.CancelFunc
}

func newGoalRun(s *Service, d *dispatch, turn *domain.Turn) *goalRun {
	return &goalRun{s: s, d: d, turn: turn, thread: d.before}
}

func (g *goalRun) markOpeningDone() {
	g.mu.Lock()
	g.openingDone = true
	g.mu.Unlock()
}

func (g *goalRun) markRunDone() {
	g.mu.Lock()
	g.runDone = true
	g.mu.Unlock()
}

func (g *goalRun) waitOpening() {
	g.mu.Lock()
	ch := g.openingCh
	g.mu.Unlock()
	if ch != nil {
		<-ch
	}
	g.mu.Lock()
	g.d.before = g.thread
	g.mu.Unlock()
}

func (g *goalRun) wait() {
	g.mu.Lock()
	opening, early := g.openingCh, g.earlyCh
	g.mu.Unlock()
	if opening != nil {
		<-opening
	}
	if early != nil {
		<-early
	}
}

// Admission has already sized and authorized the main request. Publish the
// new goal concurrently with the provider without changing that request.
func (g *goalRun) startOpening(ctx context.Context, h agent.Hooks) {
	if g.d.planner == nil || ctx.Err() != nil {
		g.markOpeningDone()
		return
	}
	before := g.d.before
	before.Target = g.d.outcome.Turn.At.Target
	settings := g.d.settings
	prompt := g.d.outcome.Turn.Prompt
	planner := g.d.planner
	ch := make(chan struct{})
	g.mu.Lock()
	g.openingCh = ch
	g.mu.Unlock()
	go func() {
		defer close(ch)
		g.prepareGoal(ctx, h, planner, settings, before, prompt)
	}()
}

func (g *goalRun) prepareGoal(ctx context.Context, h agent.Hooks, planner func(context.Context, domain.Settings, domain.Thread, string) goalDraft, settings domain.Settings, before domain.Thread, prompt string) {
	draft := planner(ctx, settings, before, prompt)
	usage := draft.usage()
	var notice, reason string
	var rev uint64

	func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		if len(usage) > 0 {
			g.turn.PlannerUsage = append(slices.Clip(g.turn.PlannerUsage), usage...)
		}
		if ctx.Err() == nil && (draft.Goal != "" || len(usage) > 0) {
			var updated domain.Thread
			var committed domain.Turn
			var applied bool
			base := *g.turn
			err := g.s.Tx.RunWritable(ctx, func(w tx.WritableTx) error {
				record := base
				current, ok, err := g.s.Threads.Thread(ctx, w, base.At.Thread)
				if err != nil {
					return err
				}
				if !ok || !current.OwnsTurn(base) {
					return domain.ErrStale
				}
				if current.GoalRevision != before.GoalRevision {
					return domain.ErrGoalChanged
				}
				applied = applyDraft(&current, &record, draft)
				if applied {
					updated = current
					if err := g.s.Threads.SaveThread(ctx, w, current); err != nil {
						return err
					}
				}
				committed = record
				return g.s.Conversation.SaveTurn(ctx, w, record)
			})
			if err == nil {
				*g.turn = committed
				if applied {
					g.thread = updated
					notice, reason, rev = committed.GoalNotice, committed.GoalReason, committed.GoalRevision
				}
			}
		}
		g.openingDone = true
	}()

	g.maybeStartEarlySteer(ctx)
	if notice != "" && h.Goal != nil {
		h.Goal(notice, reason, rev)
	}
}

func (g *goalRun) maybeStartEarlySteer(ctx context.Context) {
	if g.d.planner == nil {
		return
	}
	g.mu.Lock()
	steers := delivered(g.turn.Steers)
	if g.earlyStarted && !slices.Equal(g.earlyDelivered, steers) {
		g.earlyCancel() // nobody needs the outdated draft
	}
	// wait relies on the lock: nothing starts after the turn is cancelled.
	if ctx.Err() != nil || !g.openingDone || g.runDone || g.earlyStarted || g.thread.Goal == "" || g.thread.GoalProposal != "" {
		g.mu.Unlock()
		return
	}
	prompt := strings.Join(steers, "\n")
	if prompt == "" || !safeGoalPrompt(prompt) {
		g.mu.Unlock()
		return
	}
	g.earlyStarted = true
	g.earlyDelivered = steers
	ch := make(chan struct{})
	ctx, cancel := context.WithCancel(ctx)
	g.earlyCh, g.earlyCancel = ch, cancel
	before := g.thread
	before.Target = g.d.outcome.Turn.At.Target
	settings := g.d.settings
	planner := g.d.planner
	g.mu.Unlock()

	go func() {
		defer close(ch)
		defer cancel()
		draft := planner(ctx, settings, before, prompt)
		g.mu.Lock()
		g.earlyDraft = draft
		g.mu.Unlock()
	}()
}

// invoke joins steering acknowledgements before this runs. Reuse an early
// background draft when it covered the exact delivered steers; otherwise
// combine all delivered instructions into one planner call.
func (g *goalRun) steerGoal(ctx context.Context) goalDraft {
	steers := delivered(g.turn.Steers)
	g.mu.Lock()
	ch, covered := g.earlyCh, slices.Equal(g.earlyDelivered, steers)
	g.mu.Unlock()
	if ch != nil {
		<-ch
		g.earlyDraft.recordUsage(g.turn)
	}
	if g.d.planner == nil || ctx.Err() != nil || g.d.before.Goal == "" || g.d.before.GoalProposal != "" {
		return goalDraft{}
	}
	prompt := strings.Join(steers, "\n")
	if prompt == "" || !safeGoalPrompt(prompt) {
		return goalDraft{}
	}
	if ch != nil && covered {
		return g.earlyDraft
	}
	before := g.d.before
	before.Target = g.turn.At.Target
	draft := g.d.planner(ctx, g.d.settings, before, prompt)
	draft.recordUsage(g.turn)
	return draft
}
