// Package usecase owns transaction boundaries. Only durable identifiers and
// immutable request data cross the gap between reservation and completion.
package usecase

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/repository"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/meter"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/skills"
)

// Resolve is a pure lookup over the profiles configured at process startup.
type Registry interface {
	Resolve(provider, model string) (agent.Connection, error)
}

type Locks interface {
	tx.Locker
	TryWorkspace(context.Context, string, bool) (func(), bool, error)
	TryUseProvider(context.Context, string) (release func(), acquired bool, err error)
}

type UpstreamRegistry interface {
	Snapshot() agent.SelectUpstreams
}

// PRTools reaches the code host for the authorized turn. The project is the
// turn's checkout and threadID is the caller. Returned PR text is untrusted.
type PRTools interface {
	ReadPR(ctx context.Context, project, threadID, url string) (any, error)
	CreatePR(ctx context.Context, project, threadID string, in agent.ToolInput) (any, error)
	UpdatePR(ctx context.Context, project, threadID string, in agent.ToolInput) (any, error)
	CommentPR(ctx context.Context, project, threadID string, in agent.ToolInput) (any, error)
	MergePR(ctx context.Context, project, threadID string, in agent.ToolInput) (any, error)
}

// WorkspaceContext discovers AGENTS.md instructions and Agent Skills (SKILL.md)
// for a project directory so every CLI shares consistent project guidance.
type WorkspaceContext interface {
	LoadWorkspace(projectDir string) (agentsDoc string, available []skills.Skill)
}

type Service struct {
	CheckProvider func(string) error
	CheckRun      func(policy.Target, policy.Permission) error
	ModelCache    ModelCache
	ModelRevision func(string) (string, error)
	Installed     func(string) bool
	Settings      func() (domain.Settings, error)
	Prices        func() (meter.Prices, error)
	ContextLoader WorkspaceContext
	Upstreams     UpstreamRegistry
	Relay         agent.Delegate
	PRTools       PRTools
	ServiceCache  ServiceCache
	Workspaces    Workspaces
	Home          string
	Tx            tx.Runner
	Locks         Locks
	Threads       repository.Threads
	Conversation  repository.Conversation
	Sessions      repository.Sessions
	Receipts      repository.Receipts
	Outbox        repository.Outbox
	Queues        repository.Queues
	Memories      repository.Memories
	Quotas        repository.Quotas
	Agents        Registry
	Now           func() time.Time
}

// Submit starts a thread when Thread is empty. Its ID then equals Key.
// Retries use exactly the same request, including the original key.
type Submit domain.Submission

type Outcome struct {
	Turn     domain.Turn `json:"turn"`
	Replayed bool        `json:"replayed,omitempty"`
}

var ErrAttachmentDelivery = errors.New("attachments can only be used with normal sends; run /mention --clear before queueing or steering")

// ThreadID returns the conversation reserved for this request. New threads,
// including forks and workspace-only children, use the request key as their ID.
func (c Submit) ThreadID() string {
	if c.Thread == "" {
		return c.Key
	}
	return c.Thread
}

func (c Submit) receipt() domain.Receipt {
	data, _ := json.Marshal(c)
	return domain.Receipt{Key: c.Key, Thread: c.ThreadID(), Fingerprint: fmt.Sprintf("%x", sha256.Sum256(data))}
}

// disabled says why a CLI is off: by the administrator or by the user.
func (s *Service) disabled(provider string) error {
	if s.CheckProvider != nil {
		if err := s.CheckProvider(provider); err != nil {
			return err
		}
	}
	return ErrProviderDisabled
}

// mayRun asks the administrator's policy about an exact turn.
func (s *Service) mayRun(target policy.Target, mode policy.Permission) error {
	if s.CheckRun == nil {
		return nil
	}
	return s.CheckRun(target, mode)
}

func (s *Service) settings() (domain.Settings, bool) {
	if s.Settings == nil {
		return domain.Settings{}, false
	}
	v, err := s.Settings()
	if err != nil || v.Validate() != nil {
		return domain.Settings{}, true
	}
	return v, false
}

// Send holds the thread lock across the call, never the database transaction.
// A failed or ambiguous commit must never cause an automatic resubmission.
func (s *Service) Send(ctx context.Context, c Submit, h agent.Hooks) (Outcome, error) {
	return s.send(ctx, c, h, "", domain.Effect{})
}

func (s *Service) send(ctx context.Context, c Submit, h agent.Hooks, server string, origin domain.Effect) (Outcome, error) {
	return s.execute(ctx, c, h, dispatch{server: server, origin: origin, planner: s.planGoal})
}

func (s *Service) execute(ctx context.Context, c Submit, h agent.Hooks, d dispatch) (Outcome, error) {
	if err := domain.Submission(c).Validate(); err != nil {
		return Outcome{}, err
	}
	release, held, err := s.Locks.TryThreadLock(ctx, c.ThreadID())
	if err != nil {
		return Outcome{}, err
	}
	if held {
		defer release()
	}
	d.receipt = c.receipt()
	d.settings, d.settingsWarning = s.settings()
	if s.Upstreams != nil && d.origin.Key == "" && !c.Plan {
		d.selectUpstreams = s.Upstreams.Snapshot()
	}
	err = s.Tx.RunReadOnly(ctx, func(r tx.ReadOnlyTx) error { return s.prepare(ctx, r, c, held, &d) })
	if err == nil && held && d.outcome.Replayed && d.outcome.Turn.Status == domain.Running {
		err = s.abandon(ctx, &d.outcome.Turn)
	}
	if err != nil || d.outcome.Replayed {
		return d.outcome, err
	}
	unlockDir, heldDir, err := s.Locks.TryWorkspace(ctx, d.before.Dir(), d.before.Workspace.Captures())
	if err != nil {
		return Outcome{}, err
	}
	if !heldDir {
		return Outcome{}, ErrWorkspaceBusy
	}
	defer unlockDir()
	d.contextLoader = s.ContextLoader
	if err := d.buildContext(c); err != nil {
		return Outcome{}, err
	}
	unlock, inUse, err := s.Locks.TryUseProvider(ctx, d.connection.Target.Provider)
	if err != nil {
		return Outcome{}, err
	}
	if !inUse {
		return Outcome{}, fmt.Errorf("%s is being upgraded", d.connection.Target.Provider)
	}
	defer unlock()
	if err := s.Tx.RunWritable(ctx, func(w tx.WritableTx) error { return s.submit(ctx, w, c, &d) }); err != nil {
		return Outcome{}, err
	}
	if d.outcome.Replayed {
		return d.outcome, nil
	}
	if h.Started != nil {
		h.Started(c.ThreadID(), c.Key)
	}
	turn := d.outcome.Turn
	if !c.Shadow || c.SkipAutoGoal || c.RanShell || s.Settings == nil || d.settingsWarning ||
		d.origin.Key != "" || d.before.DelegatedBy != "" || d.before.GoalCleared || d.before.GoalPending() || !safeGoalPrompt(c.Text) {
		d.planner = nil
	}
	planCtx, cancelPlan := context.WithCancel(ctx)
	goals := newGoalRun(s, &d, &turn)
	defer goals.wait()
	defer cancelPlan()
	reply, runErr := s.runInWorkspace(planCtx, &d, c, h, &turn, goals)
	if err := ctx.Err(); err != nil && runErr != nil {
		runErr = err
	}
	goals.waitOpening()
	turn = turn.WithResult(reply, runErr, d.request.Ephemeral)
	steered := goals.steerGoal(planCtx)
	// Stopping the provider cannot cancel the transaction recording that stop.
	commitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := s.finishWithGoal(commitCtx, &turn, steered, d.before.GoalRevision); err != nil {
		return Outcome{}, fmt.Errorf("cannot confirm turn %s; inspect before retrying: %w", turn.Key, err)
	}
	if turn.GoalRevision > d.before.GoalRevision && h.Goal != nil {
		h.Goal(turn.GoalNotice, turn.GoalReason, turn.GoalRevision)
	}
	// Preserve missing-CLI failures for delegated children so fallback can try the next candidate.
	if d.origin.Key != "" && errors.Is(runErr, agent.ErrNotInstalled) {
		return Outcome{Turn: turn}, runErr
	}
	return Outcome{Turn: turn}, nil
}

func (s *Service) finish(ctx context.Context, turn *domain.Turn) error {
	return s.finishWithGoal(ctx, turn, goalDraft{}, 0)
}

func (s *Service) finishWithGoal(ctx context.Context, turn *domain.Turn, steered goalDraft, expected uint64) error {
	var done domain.Completion
	err := s.Tx.RunWritable(ctx, func(w tx.WritableTx) error {
		id := turn.At.Thread
		current, ok, err := s.Threads.Thread(ctx, w, id)
		if err != nil {
			return err
		}
		if !ok {
			return domain.ErrStale
		}
		done, err = current.Finish(*turn, s.Now())
		if err != nil {
			return err
		}
		if done.Thread.GoalRevision == expected && done.Thread.Goal != "" {
			applyDraft(&done.Thread, &done.Turn, steered)
		}
		if err := s.Outbox.Retire(ctx, w, domain.Effect{Thread: id, Key: turn.Key}); err != nil {
			return err
		}
		if done.Turn.Status != domain.Completed {
			if err := s.pauseWaiting(ctx, w, id); err != nil {
				return err
			}
		}
		if err := s.Threads.SaveThread(ctx, w, done.Thread); err != nil {
			return err
		}
		if native, ok := done.Session(); ok {
			if err := s.Sessions.SaveSession(ctx, w, native); err != nil {
				return err
			}
		}
		if err := s.rememberPreference(ctx, w, done.Thread, &done.Turn); err != nil {
			return err
		}
		if stop := done.Turn.Reply.Usage.Limit; s.Quotas != nil && stop != nil {
			if q := quotaStop(done.Turn, stop, false); q.Valid() {
				if err := s.Quotas.SaveQuota(ctx, w, q); err != nil {
					return err
				}
			}
		}
		return s.Conversation.SaveTurn(ctx, w, done.Turn)
	})
	if err == nil {
		*turn = done.Turn
	}
	return err
}
