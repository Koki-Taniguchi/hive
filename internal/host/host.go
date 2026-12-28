// Package host exposes one local API to the terminal and the Unix transport.
package host

import (
	"context"
	"errors"
	"sync"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/catalog"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/meter"
	"github.com/Koki-Taniguchi/hive/internal/models"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// ErrLost means that a server took a request and nobody knows what became of it.
var ErrLost = errors.New("server connection lost, inspect thread before retrying")

type Op string

const (
	ServerStatus Op = "server_status"
	Shutdown     Op = "server_shutdown"
	Send         Op = "send"
	Ask          Op = "ask"
	Compare      Op = "compare"
	Follow       Op = "follow"
	List         Op = "list"
	Organize     Op = "organize"
	Inspect      Op = "inspect"
	Rewind       Op = "rewind"
	Context      Op = "context"
	Move         Op = "move"
	Show         Op = "show"
	Compact      Op = "compact"
	Clear        Op = "clear"
	SetGoal      Op = "set_goal"
	ResolveGoal  Op = "resolve_goal"
	Configure    Op = "configure"
	Stop         Op = "stop"
	Steer        Op = "steer"
	Status       Op = "status"
	Notes        Op = "notes"
	EditNote     Op = "edit_note"
	AutoMemory   Op = "auto_memory"
	Usage        Op = "usage"
	Models       Op = "models"
	CheckModels  Op = "check_models"
	Enqueue      Op = "enqueue"
	Queue        Op = "queue"
	ChangeQueue  Op = "change_queue"
	Translate    Op = "translate"
	Prepare      Op = "prepare"
)

type Request struct {
	// Background marks quota checks and early starts for the client. They must
	// never start or recycle a server.
	Background      bool                 `json:"-"`
	Choices         []string             `json:"choices,omitempty"`
	Refresh         bool                 `json:"refresh,omitempty"`
	CurrentProfiles bool                 `json:"current_profiles,omitempty"`
	Period          string               `json:"period,omitempty"`
	GroupBy         string               `json:"group_by,omitempty"`
	Rewind          usecase.Rewind       `json:"rewind,omitzero"`
	Inspection      domain.Inspection    `json:"inspection,omitzero"`
	Query           catalog.Query        `json:"query,omitzero"`
	Edit            usecase.ThreadChange `json:"edit,omitzero"`
	Op              Op                   `json:"op"`
	Detach          bool                 `json:"detach,omitempty"`
	Submit          usecase.Submit       `json:"submit,omitzero"`
	Change          usecase.QueueChange  `json:"change,omitzero"`
	Thread          string               `json:"thread,omitempty"`
	Key             string               `json:"key,omitempty"`
	Project         string               `json:"project,omitempty"`
	Name            string               `json:"name,omitempty"`
	Value           *string              `json:"value,omitempty"`
	Match           string               `json:"match,omitempty"`
	Expected        *uint64              `json:"expected,omitempty"`
	Accept          *bool                `json:"accept,omitempty"`
	Undo            bool                 `json:"undo,omitempty"`
	Enable          bool                 `json:"enable,omitempty"`
	Provider        string               `json:"provider,omitempty"`
	Model           string               `json:"model,omitempty"`
	Summary         string               `json:"summary,omitempty"`
	Language        string               `json:"language,omitempty"`

	// Earlier belongs to Ask.
	Earlier []usecase.AsideExchange `json:"earlier,omitempty"`
}

// MatchesStart binds the first event and subsequent approval prompts to
// this submission. A follower only observes an already started turn.
func (q Request) MatchesStart(e domain.Effect) bool {
	return q.Op == Send && q.Submit.Key != "" && e.Thread == q.Submit.ThreadID() && e.Key == q.Submit.Key
}

type ServerInfo struct {
	PID         int    `json:"pid"`
	IdleSeconds int64  `json:"idle_seconds"`
	Calls       int    `json:"calls"`
	Running     int    `json:"running"`
	Workers     int    `json:"workers"`
	Profile     string `json:"profile,omitempty"`
	Build       string `json:"build,omitempty"`
	Version     string `json:"version,omitempty"`
}

type Response struct {
	Models      *models.Catalog        `json:"models,omitempty"`
	Comparison  *usecase.Comparison    `json:"comparison,omitempty"`
	Compacted   int                    `json:"compacted,omitempty"`
	Server      *ServerInfo            `json:"server,omitempty"`
	Pending     *domain.Turn           `json:"pending,omitempty"`
	Report      *meter.Report          `json:"report,omitempty"`
	Output      string                 `json:"output,omitempty"`
	Status      *usecase.ThreadStatus  `json:"status,omitempty"`
	Steered     *SteerResult           `json:"steered,omitempty"`
	Accepted    *domain.Effect         `json:"accepted,omitempty"`
	Outcome     *usecase.Outcome       `json:"outcome,omitempty"`
	Aside       *usecase.Aside         `json:"aside,omitempty"`
	Translation *usecase.Translation   `json:"translation,omitempty"`
	Threads     []domain.Thread        `json:"threads,omitempty"`
	Timeline    *usecase.Timeline      `json:"timeline,omitempty"`
	Memory      *domain.Memory         `json:"memory,omitempty"`
	Usage       []usecase.Observation  `json:"usage,omitempty"`
	Enqueued    *usecase.EnqueueResult `json:"enqueued,omitempty"`
	Queue       *usecase.QueueView     `json:"queue,omitempty"`
}

type SteerResult struct {
	Thread   string         `json:"thread"`
	Run      string         `json:"run"`
	Key      string         `json:"key"`
	Delivery agent.Delivery `json:"delivery"`
}

// Rejected means that the text did not reach the turn and can be sent again.
func (r SteerResult) Rejected() bool { return r.Delivery == agent.Rejected }

// All callbacks are synchronous, serial and scoped to a single call.
type Events struct {
	Details  bool
	Activity func(activity.Event)
	Started  func(thread, key string)
	Goal     func(notice, reason string, revision uint64)
	Text     func(string)
	Thinking func(string)
	// Narration receives complete progress notes. See agent.Hooks.
	Narration func(string)
	Confirm   func(context.Context, agent.Approval) agent.Decision
	Input     func(context.Context, agent.Question) []string
}

// Report filters at both ends of IPC. A viewer can subscribe to progress
// without receiving any transient details from the initiating terminal.
func (h Events) Report(e activity.Event) {
	if h.Activity == nil {
		return
	}
	if !h.Details && !e.Reconnecting() {
		if e.Delta {
			return
		}
		filtered := activity.Event{Item: e.Item, Tool: e.Tool, Parent: e.Parent, Agent: e.Agent}
		if e.Item.Kind == activity.Delegate {
			filtered.Input = e.Input
		}
		e = filtered
	}
	h.Activity(e)
}

type Executor interface {
	Call(context.Context, Request, Events) (Response, error)
}

type Local struct {
	s       Services
	mu      sync.Mutex
	running map[domain.Effect]runHandle
	server  string
	workers *workers
}

type runHandle struct {
	stream     *stream
	cancel     context.CancelFunc
	stopping   <-chan struct{}
	done       chan struct{}
	steer      agent.SteerFunc
	waitingFor string
	sending    bool
}

func (l *Local) sender(effect domain.Effect, reserve bool) agent.SteerFunc {
	l.mu.Lock()
	defer l.mu.Unlock()
	handle := l.running[effect]
	if handle.waitingFor != "" || handle.sending || handle.steer == nil {
		return nil
	}
	// Cancellation closes admission immediately. The driver and the
	// durable turn can still be shutting down until done is closed.
	select {
	case <-handle.stopping:
		return nil
	default:
	}
	if reserve {
		handle.sending = true
		l.running[effect] = handle
	}
	return handle.steer
}

func (l *Local) releaseSender(effect domain.Effect, lost bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if handle, ok := l.running[effect]; ok {
		handle.sending = false
		if lost {
			// A timed-out or broken channel cannot receive another reply.
			// PriorSteer still answers retries from the durable record.
			handle.steer = nil
		}
		l.running[effect] = handle
	}
}

func New(s Services) *Local {
	return &Local{s: s, running: map[domain.Effect]runHandle{}}
}

func (l *Local) Call(ctx context.Context, q Request, events Events) (r Response, err error) {
	if l.workers != nil && l.workers.ctx.Err() != nil {
		return r, l.workers.ctx.Err()
	}
	switch q.Op {
	case Follow:
		return l.follow(ctx, domain.Effect{Thread: q.Thread, Key: q.Key}, events)
	case Compare:
		v, e := l.s.PrepareComparison(ctx, q.Submit, q.Choices)
		r.Comparison, err = &v, e
	case Send:
		if q.Detach {
			return r, errors.New("--detach requires hive serve")
		}
		return l.execute(ctx, events, func(run context.Context, h agent.Hooks) (usecase.Outcome, error) {
			return l.s.Send(run, q.Submit, h)
		})
	case Ask:
		v, e := l.s.Ask(ctx, q.Submit, q.Earlier, l.progress(q.Submit.Thread),
			agent.Hooks{Text: events.Text, Activity: events.Report, Details: events.Details && events.Activity != nil})
		r.Aside, err = &v, e
	case Translate:
		if q.Value == nil {
			return r, errors.New("nothing to translate")
		}
		v, e := l.s.Translate(ctx, q.Thread, q.Project, q.Language, *q.Value)
		r.Translation, err = &v, e
	case Prepare:
		err = l.s.PrepareTurn(ctx, q.Submit)
	case Enqueue:
		v, e := l.s.Enqueue(ctx, q.Submit, l.server)
		r.Enqueued, err = &v, e
		if err == nil && v.Waiting && !v.Paused {
			l.wake(v.Thread)
		}
	case Queue:
		v, e := l.s.Queue(ctx, q.Thread, l.server)
		r.Queue, err = &v, e
	case ChangeQueue:
		err = l.s.ChangeQueue(ctx, q.Thread, l.server, q.Change)
		if err == nil {
			l.wake(q.Thread)
		}
	case Steer:
		c := q.Submit
		if !c.Files.Empty() || c.ShellContext != "" {
			return r, usecase.ErrAttachmentDelivery
		}
		effect := domain.Effect{Thread: c.Thread, Key: q.Key}
		sender := l.sender(effect, true)
		v := SteerResult{Thread: c.Thread, Run: q.Key, Key: c.Key}
		if sender != nil {
			v.Delivery, err = sender(ctx, c.Key, c.Text)
			l.releaseSender(effect, v.Delivery == agent.Unknown && err != nil)
		}
		if sender == nil || errors.Is(err, domain.ErrStale) {
			v.Delivery, err = l.s.PriorSteer(ctx, c.Thread, q.Key, c.Key, c.Text)
		}
		r.Steered = &v
	case Stop:
		l.mu.Lock()
		cancel := l.running[domain.Effect{Thread: q.Thread, Key: q.Key}].cancel
		l.mu.Unlock()
		if cancel == nil {
			return r, domain.ErrStale
		}
		cancel()
	case List:
		r.Threads, err = l.s.Find(ctx, q.Query)
	case Inspect:
		r.Output, err = l.s.Inspect(ctx, q.Thread, q.Key, q.Inspection)
	case Rewind:
		err = l.s.Rewind(ctx, q.Thread, q.Key, q.Rewind)
	case Context:
		v, e := l.s.Context(ctx, q.Thread)
		r.Timeline, err = &v, e
		if e == nil && v.Thread.Active != "" {
			effect := domain.Effect{Thread: q.Thread, Key: v.Thread.Active}
			h := l.handle(effect)
			pending, e := l.s.ObservedTurn(ctx, effect)
			if e != nil {
				return Response{}, e
			}
			if h.stream != nil || pending.Status != domain.Running {
				r.Pending = &pending
			}
		}
	case Move:
		err = l.s.Move(ctx, q.Thread, q.Project)
	case Organize:
		err = l.s.Organize(ctx, q.Thread, q.Edit)
	case Status:
		v, e := l.s.Status(ctx, q.Thread, l.server)
		effect := domain.Effect{Thread: q.Thread, Key: v.Thread.Active}
		v.CanSteer = l.sender(effect, false) != nil
		if h := l.handle(effect); h.stream != nil {
			v.WaitingFor = h.waitingFor
			v.RunningTools, v.FinishedTools = h.stream.counts()
		}
		r.Status, err = &v, e
	case Show:
		v, e := l.s.Show(ctx, q.Thread)
		r.Timeline, err = &v, e
	case Compact:
		if q.Summary != "" {
			if sc, ok := l.s.Threads.(interface {
				CompactWithSummary(ctx context.Context, thread, through, summary string) (int, error)
			}); ok {
				r.Compacted, err = sc.CompactWithSummary(ctx, q.Thread, q.Key, q.Summary)
				break
			}
		}
		r.Compacted, err = l.s.Compact(ctx, q.Thread)
	case Clear:
		err = l.s.ClearFor(ctx, q.Thread, q.Key)
	case SetGoal:
		if q.Value == nil || q.Expected == nil {
			return Response{}, errors.New("goal and revision are required")
		}
		err = l.s.SetGoal(ctx, q.Thread, *q.Value, *q.Expected)
	case ResolveGoal:
		if q.Accept == nil || q.Expected == nil {
			return Response{}, errors.New("goal decision and revision are required")
		}
		err = l.s.ResolveGoal(ctx, q.Thread, *q.Accept, *q.Expected)
	case Configure:
		err = l.s.Configure(ctx, q.Thread, q.Provider, q.Model)
	case Notes:
		v, e := l.s.ReadNotes(ctx, q.Project, q.Name, q.Match)
		r.Memory, err = &v, e
	case AutoMemory:
		err = l.s.SetAutomatic(ctx, q.Project, q.Enable)
	case EditNote:
		err = l.s.ChangeNote(ctx, q.Project, q.Name, q.Value, q.Expected, q.Undo)
	case Models, CheckModels:
		query := l.s.Models
		if q.Op == CheckModels {
			query = l.s.CheckModels
		}
		v, e := query(ctx, q.Project, q.Provider, q.Refresh)
		if e != nil {
			return Response{}, e
		}
		if q.Op == CheckModels {
			// Timer ticks need only the refresh status and snapshot time.
			// The picker requests the options when it needs them.
			v.Options = nil
		}
		r.Models = &v
	case Usage:
		if q.Refresh || q.Provider != "" || q.CurrentProfiles {
			if q.Period != "" || q.GroupBy != "" || q.Thread != "" || q.Model != "" {
				return Response{}, errors.New("account usage cannot be grouped or scoped to a period, model or thread")
			}
			r.Usage, err = l.s.CheckUsage(ctx, q.Provider, q.Refresh)
		} else if q.Period != "" || q.GroupBy != "" {
			report, e := l.s.Report(ctx, q.Thread, q.Period, q.Model, q.GroupBy)
			r.Report, err = &report, e
		} else {
			r.Usage, err = l.s.Usage(ctx, q.Thread)
		}
	default:
		return Response{}, errors.New("unknown operation")
	}
	return r, err
}

func (l *Local) execute(ctx context.Context, events Events, attempt func(context.Context, agent.Hooks) (usecase.Outcome, error)) (Response, error) {
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	var owned domain.Effect
	var live stream
	defer func() {
		// A replay never replaces or removes the original caller's handle.
		if owned.Key != "" {
			l.mu.Lock()
			close(l.running[owned].done)
			delete(l.running, owned)
			l.mu.Unlock()
		}
	}()
	// The sole provider reader cannot acknowledge steering while waiting
	// for a question or an approval to be answered.
	markWaiting := func(waiting string) {
		l.mu.Lock()
		defer l.mu.Unlock()
		if handle, ok := l.running[owned]; ok {
			handle.waitingFor = waiting
			l.running[owned] = handle
		}
	}
	hooks := agent.Hooks{
		Goal:    events.Goal,
		Details: events.Details && events.Activity != nil,
		Activity: func(e activity.Event) {
			live.observe(e)
			if e.Reconnecting() {
				live.notify(e)
			} else if !e.Delta {
				live.record(e.Item)
			}
			events.Report(e)
		},
		Input: func(q agent.Question) []string {
			if events.Input == nil {
				return nil
			}
			markWaiting("input")
			defer markWaiting("")
			return events.Input(run, q)
		},
		Text: func(text string) {
			live.append(text)
			if events.Text != nil {
				events.Text(text)
			}
		},
		Thinking:  events.Thinking,
		Narration: events.Narration,
		Steering: func(send agent.SteerFunc) {
			l.mu.Lock()
			if handle, ok := l.running[owned]; ok {
				handle.steer = send
				l.running[owned] = handle
			}
			l.mu.Unlock()
		},
		Started: func(id, key string) {
			owned = domain.Effect{Thread: id, Key: key}
			l.mu.Lock()
			l.running[owned] = runHandle{stream: &live, cancel: cancel, stopping: run.Done(), done: make(chan struct{})}
			l.mu.Unlock()
			if events.Started != nil {
				events.Started(id, key)
			}
		},
		Confirm: func(a agent.Approval) agent.Decision {
			if events.Confirm == nil {
				return agent.Decision{}
			}
			markWaiting("approval")
			defer markWaiting("")
			return events.Confirm(run, a)
		},
	}
	v, err := attempt(run, hooks)
	if err != nil {
		return Response{}, err
	}
	return Response{Outcome: &v}, nil
}
