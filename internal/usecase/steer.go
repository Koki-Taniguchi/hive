package usecase

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

var (
	ErrSteerUnavailable = errors.New("this run is not ready for steering; check the active request ID and provider")
	ErrSteerBusy        = errors.New("another steering request is pending")
	ErrSteerLimit       = domain.ErrSteerLimit
)

// A user who turned the prompts off does not expect one and may be away, but a
// CLI still asks about a few dangerous commands.
const unattendedApproval = 10 * time.Minute

// Plan mode may expose read-only memory, but providers reject any live
// delegation callback in a plan. Keep admission and tool dispatch in sync.
func hasStepRelay(turn domain.Turn) bool {
	return !turn.Plan && (turn.At.Tools.Targets != "" || turn.At.Tools.Services != "" || turn.Shadow && turn.At.Tools.Enabled)
}

// End the provider's ability to ask questions and delegate before the
// post-run checkpoint or completion transaction starts.
func (s *Service) invoke(ctx context.Context, d *dispatch, h agent.Hooks, turn *domain.Turn, goals *goalRun) (agent.Result, error) {
	live, stop := context.WithCancel(ctx)
	var stopChildren func()
	defer func() {
		stop()
		if stopChildren != nil {
			stopChildren()
		}
	}()
	if confirm := h.Confirm; confirm != nil {
		h.Confirm = func(a agent.Approval) agent.Decision {
			a.Dir = cmp.Or(a.Dir, d.request.Dir) // A child has set its own.
			return confirm(a)
		}
	}
	h = h.ForTurn(live, d.outcome.Turn.Key, d.outcome.Turn.Plan)
	if confirm := h.Confirm; confirm != nil && d.outcome.Turn.At.Permission == policy.Bypass {
		h.Confirm = func(a agent.Approval) agent.Decision {
			a.Timeout = unattendedApproval
			return confirm(a)
		}
	}
	if hasStepRelay(d.outcome.Turn) {
		h, stopChildren = s.bindDelegationWithCleanup(live, d, h)
	}
	driver, request := d.connection.Driver, d.request
	// steerGate rejects overlapping steering calls with TryLock; goals.mu
	// guards the journaled turn across steering and the opening goal planner.
	var steerGate sync.Mutex
	steers := func() []domain.Steer {
		goals.mu.Lock()
		defer goals.mu.Unlock()
		return slices.Clone(turn.Steers)
	}
	publish := h.Steering
	if publish == nil {
		return runConnected(live, driver, request, h, steers)
	}
	h.Steering = func(send agent.SteerFunc) {
		if send == nil {
			publish(nil) // no provider is running
			return
		}
		publish(func(call context.Context, key, text string) (agent.Delivery, error) {
			if !steerGate.TryLock() {
				return "", ErrSteerBusy
			}
			defer steerGate.Unlock()
			delivery, err := func() (agent.Delivery, error) {
				goals.mu.Lock()
				defer goals.mu.Unlock()
				if live.Err() != nil {
					return "", domain.ErrStale
				}
				limited, cancel := context.WithTimeout(call, 20*time.Second)
				// The host can outlive its driver. A pending steering call
				// must stop as soon as either the caller or driver is done.
				detach := context.AfterFunc(live, cancel)
				defer detach()
				defer cancel()
				return s.steer(limited, turn, key, text, send)
			}()
			if delivery == agent.Accepted || delivery == agent.Queued {
				goals.maybeStartEarlySteer(ctx)
			}
			return delivery, err
		})
	}
	result, err := runConnected(live, driver, request, h, steers)
	stop()
	// The driver closes its control channel on exit. Join the outstanding
	// acknowledgement before finish can replace the running turn.
	steerGate.Lock()
	steerGate.Unlock()
	return result, err
}

// PriorSteer answers retries even after the child is gone, without publishing
// a way to inject into the next turn.
func (s *Service) PriorSteer(ctx context.Context, id, run, key, text string) (agent.Delivery, error) {
	var result agent.Delivery
	err := s.Tx.RunReadOnly(ctx, func(r tx.ReadOnlyTx) error {
		turn, ok, err := s.Conversation.Turn(ctx, r, run)
		if err != nil {
			return err
		}
		if !ok || !turn.MatchesRequest(id, run) {
			return domain.ErrStale
		}
		result, err = turn.SteerDelivery(key, text)
		if err == nil && result == "" {
			if turn.Status == domain.Running {
				return ErrSteerUnavailable
			}
			return domain.ErrStale
		}
		return err
	})
	return result, err
}

func (s *Service) steer(ctx context.Context, turn *domain.Turn, key, text string, send agent.SteerFunc) (agent.Delivery, error) {
	attempt, previous, err := turn.ReserveSteer(key, text, s.Now())
	if err != nil || previous != "" {
		return previous, err
	}
	save := func(ctx context.Context, record domain.Turn) error {
		return s.Tx.RunWritable(ctx, func(w tx.WritableTx) error {
			return s.Conversation.SaveTurn(ctx, w, record)
		})
	}
	if err := s.Tx.RunWritable(ctx, func(w tx.WritableTx) error {
		// A retried request may have become a run of its own.
		if known, err := s.knownRun(ctx, w, key); err != nil || known {
			return cmp.Or(err, domain.ErrConflict)
		}
		return s.Conversation.SaveTurn(ctx, w, attempt.Pending())
	}); err != nil {
		return "", err
	}
	reply, err := send(ctx, key, text)
	record, status := attempt.Resolve(reply)
	commit, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if failure := save(commit, record); failure != nil {
		*turn, _ = attempt.Resolve(agent.Unknown)
		return agent.Unknown, fmt.Errorf("cannot confirm steering result for %s; inspect history before retrying: %w", key, failure)
	}
	*turn = record
	return status, err
}
