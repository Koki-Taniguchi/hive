package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

const (
	idleRuns    = 3
	idleLimit   = 5 * time.Minute
	openTimeout = 2 * time.Minute
)

// Idle holds CLIs that were started before their message was known. They
// spend one to five seconds on their own setup, such as signing in or starting
// the user's MCP servers, which can overlap with the user's typing. An idle CLI has received no conversation, and none of the
// hive tools can be called through it until a turn adopts it.
type Idle struct {
	mu     sync.Mutex
	closed bool
	runs   []*idleRun // oldest first
	group  sync.WaitGroup
}

type idleRun struct {
	key    string
	cancel context.CancelFunc
	offer  chan adoption
	ended  chan struct{}
}

type adoption struct {
	request agent.Request
	hooks   agent.Hooks
	out     *answer
	result  chan error
}

// errNotAdopted means that the turn has not reached the CLI, so a new process
// can still run it.
var errNotAdopted = errors.New("the prepared CLI is unavailable")

// opened is a CLI that is ready for its first message.
type opened struct {
	read func() error // handles one message while no turn is running
	run  func(agent.Request, agent.Hooks, *answer) error
}

// Close ends every CLI that no turn has adopted, and waits for the cleanup.
func (i *Idle) Close() {
	i.mu.Lock()
	i.closed = true
	for _, run := range i.runs {
		run.cancel()
	}
	i.runs = nil
	i.mu.Unlock()
	i.group.Wait()
}

func (i *Idle) start(key string, serve func(context.Context, *idleRun) error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.closed {
		return
	}
	for _, run := range i.runs {
		if run.key == key {
			return
		}
	}
	if len(i.runs) == idleRuns {
		i.runs[0].cancel()
		i.runs = i.runs[1:]
	}
	ctx, cancel := context.WithCancel(context.Background())
	run := &idleRun{key: key, cancel: cancel, offer: make(chan adoption), ended: make(chan struct{})}
	i.runs = append(i.runs, run)
	i.group.Go(func() {
		defer cancel()
		defer i.remove(run)
		defer close(run.ended)
		_ = serve(ctx, run)
	})
}

func (i *Idle) remove(gone *idleRun) {
	i.mu.Lock()
	defer i.mu.Unlock()
	for n, run := range i.runs {
		if run == gone {
			i.runs = append(i.runs[:n:n], i.runs[n+1:]...)
			return
		}
	}
}

func (i *Idle) take(key string) *idleRun {
	i.mu.Lock()
	defer i.mu.Unlock()
	for n, run := range i.runs {
		if run.key == key {
			i.runs = append(i.runs[:n:n], i.runs[n+1:]...)
			return run
		}
	}
	return nil
}

// adopt hands the turn to the CLI, which may still be starting.
func (run *idleRun) adopt(ctx context.Context, r agent.Request, h agent.Hooks, out *answer) error {
	stop := context.AfterFunc(ctx, run.cancel)
	defer stop()
	turn := adoption{request: r, hooks: h, out: out, result: make(chan error, 1)}
	select {
	case run.offer <- turn:
	case <-run.ended:
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errNotAdopted
	}
	err := <-turn.result
	if err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// wait handles messages from the CLI until a turn arrives, so that a full pipe
// cannot block it and an exit is noticed.
func (run *idleRun) wait(w *pump, read func() error) (adoption, error) {
	expired := time.NewTimer(idleLimit)
	defer expired.Stop()
	for {
		select {
		case turn := <-run.offer:
			return turn, nil
		case <-expired.C:
			return adoption{}, errNotAdopted
		case frame, ok := <-w.frames:
			if !ok {
				return adoption{}, w.err
			}
			w.next = frame
			if err := read(); err != nil {
				return adoption{}, err
			}
		}
	}
}

// pump reads ahead, so that waiting for the CLI can be combined with waiting
// for a turn.
type pump struct {
	Wire
	frames chan json.RawMessage
	next   json.RawMessage
	err    error // set before frames is closed
}

func newPump(ctx context.Context, w Wire) *pump {
	p := &pump{Wire: w, frames: make(chan json.RawMessage)}
	go func() {
		defer close(p.frames)
		for {
			var frame json.RawMessage
			if p.err = w.Receive(&frame); p.err != nil {
				return
			}
			select {
			case p.frames <- frame:
			case <-ctx.Done():
				p.err = ctx.Err()
				return
			}
		}
	}()
	return p
}

func (p *pump) Receive(v any) error {
	frame := p.next
	p.next = nil
	if frame == nil {
		var ok bool
		if frame, ok = <-p.frames; !ok {
			return p.err
		}
	}
	if json.Unmarshal(frame, v) != nil {
		return errors.New("invalid JSON from provider")
	}
	return nil
}

func (a adapter) preparable(r agent.Request) bool {
	return a.idle != nil && a.open != nil && !r.Plan && !r.ReadOnly && !r.Quick && r.ResumeID == ""
}

// Everything that a CLI learns when it starts. The rest arrives with the turn.
func (a adapter) idleKey(r agent.Request) string {
	return fmt.Sprintf("%q %q %q %q %q %t %+v %q %+v", a.binary, r.Dir, r.Model, r.Effort, r.Permission, r.Grant.Secret != "", r.Access, r.SkillDirs, r.Connectors)
}

// Prepare starts the CLI for a turn that is expected soon. It never reports an
// error: the turn then starts its own process and reports the problem itself.
func (a adapter) Prepare(r agent.Request) {
	r.Ephemeral = a.ephemeral || r.Ephemeral
	if !a.preparable(r) || a.check(r) != nil {
		return
	}
	r.Prompt, r.Context, r.Instructions, r.Delegate = "", "", "", nil
	a.idle.start(a.idleKey(r), func(ctx context.Context, run *idleRun) error { return a.serveIdle(ctx, run, r) })
}

func (a adapter) serveIdle(ctx context.Context, run *idleRun, r agent.Request) error {
	activate := func(agent.Request) error { return nil }
	if r.Grant.Secret != "" {
		if a.tools == nil {
			return errNotAdopted
		}
		servers, bind, release, err := a.tools.Prepare(ctx, r, a.binary, a.env)
		if err != nil {
			return err
		}
		defer release()
		r.Servers, activate = servers, bind
	}
	var turn adoption
	err := a.transport.Exchange(ctx, a.launch(r), func(w Wire) error {
		reader := newPump(ctx, w)
		slow := time.AfterFunc(openTimeout, run.cancel)
		var scratch answer
		ready, err := a.open(reader, r, agent.Hooks{}, &scratch)
		slow.Stop()
		if err != nil {
			return err
		}
		if turn, err = run.wait(reader, ready.read); err != nil {
			return err
		}
		if activate(turn.request) != nil {
			return errNotAdopted
		}
		turn.request.Servers = r.Servers // bound before the turn existed
		return ready.run(turn.request, turn.hooks, turn.out)
	})
	if turn.result != nil {
		turn.result <- err
	}
	return err
}
