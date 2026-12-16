// Package host exposes one local API to the terminal and the Unix transport.
package host

import (
	"context"
	"errors"
	"sync"

	"hive/internal/agent"
	"hive/internal/domain"
	"hive/internal/usecase"
)

type Op string

const (
	Send      Op = "send"
	List      Op = "list"
	Show      Op = "show"
	Clear     Op = "clear"
	Configure Op = "configure"
	Stop      Op = "stop"
	Notes     Op = "notes"
	EditNote  Op = "edit_note"
	Usage     Op = "usage"
)

type Request struct {
	Op       Op             `json:"op"`
	Detach   bool           `json:"detach,omitempty"`
	Submit   usecase.Submit `json:"submit,omitzero"`
	Thread   string         `json:"thread,omitempty"`
	Key      string         `json:"key,omitempty"`
	Project  string         `json:"project,omitempty"`
	Name     string         `json:"name,omitempty"`
	Value    *string        `json:"value,omitempty"`
	Provider string         `json:"provider,omitempty"`
	Model    string         `json:"model,omitempty"`
}

type Response struct {
	Accepted *domain.Effect        `json:"accepted,omitempty"`
	Outcome  *usecase.Outcome      `json:"outcome,omitempty"`
	Threads  []domain.Thread       `json:"threads,omitempty"`
	Timeline *usecase.Timeline     `json:"timeline,omitempty"`
	Memory   *domain.Memory        `json:"memory,omitempty"`
	Usage    []usecase.Observation `json:"usage,omitempty"`
}

// All callbacks are synchronous, serial and scoped to a single call.
type Events struct {
	Started func(thread, key string)
	Text    func(string)
	Confirm func(context.Context, agent.Approval) bool
}

type Executor interface {
	Call(context.Context, Request, Events) (Response, error)
}

type Local struct {
	s       *usecase.Service
	mu      sync.Mutex
	running map[domain.Effect]context.CancelFunc
}

func New(s *usecase.Service) *Local {
	return &Local{s: s, running: map[domain.Effect]context.CancelFunc{}}
}

func (l *Local) Call(ctx context.Context, q Request, events Events) (r Response, err error) {
	switch q.Op {
	case Send:
		if q.Detach {
			return r, errors.New("--detach requires hive serve")
		}
		return l.send(ctx, q.Submit, events)
	case Stop:
		l.mu.Lock()
		cancel := l.running[domain.Effect{Thread: q.Thread, Key: q.Key}]
		l.mu.Unlock()
		if cancel == nil {
			return r, domain.ErrStale
		}
		cancel()
	case List:
		r.Threads, err = l.s.List(ctx)
	case Show:
		v, e := l.s.Show(ctx, q.Thread)
		r.Timeline, err = &v, e
	case Clear:
		err = l.s.Clear(ctx, q.Thread)
	case Configure:
		err = l.s.Configure(ctx, q.Thread, q.Provider, q.Model)
	case Notes:
		v, e := l.s.Notes(ctx, q.Project)
		r.Memory, err = &v, e
	case EditNote:
		err = l.s.EditNote(ctx, q.Project, q.Name, q.Value)
	case Usage:
		r.Usage, err = l.s.Usage(ctx, q.Thread)
	default:
		return Response{}, errors.New("unknown operation")
	}
	return r, err
}

func (l *Local) send(ctx context.Context, q usecase.Submit, events Events) (Response, error) {
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	var owned domain.Effect
	defer func() {
		// A replay never replaces or removes the original caller's handle.
		if owned.Key != "" {
			l.mu.Lock()
			delete(l.running, owned)
			l.mu.Unlock()
		}
	}()
	hooks := agent.Hooks{
		Text: events.Text,
		Started: func(id, key string) {
			owned = domain.Effect{Thread: id, Key: key}
			l.mu.Lock()
			l.running[owned] = cancel
			l.mu.Unlock()
			if events.Started != nil {
				events.Started(id, key)
			}
		},
		Confirm: func(a agent.Approval) bool {
			return events.Confirm != nil && events.Confirm(run, a)
		},
	}
	v, err := l.s.Send(run, q, hooks)
	if err != nil {
		return Response{}, err
	}
	return Response{Outcome: &v}, nil
}
