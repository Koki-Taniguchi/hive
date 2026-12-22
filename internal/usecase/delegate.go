package usecase

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/catalog"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

type threadReader interface {
	Thread(context.Context, tx.ReadOnlyTx, string) (domain.Thread, bool, error)
}

// Only the process holding the parent's lease can create a child. Do not
// import the parent's messages, grant, native session or automatic memory.
func childWorkspace(ctx context.Context, r tx.ReadOnlyTx, src threadReader, t *domain.Thread, c Submit, origin domain.Effect) (domain.Thread, error) {
	p, ok, err := src.Thread(ctx, r, origin.Thread)
	if err != nil {
		return p, err
	}
	if !ok || p.Active != origin.Key || p.ID != origin.Thread || p.ID != c.Parent || p.Layout.Section == catalog.Archived {
		return p, domain.ErrStale
	}
	t.Project, t.Parent, t.DelegatedBy = p.Project, p.ID, origin.Key
	if !c.Worktree {
		t.Workspace = p.Workspace
	}
	return p, nil
}

// MCP requests may arrive while the native CLI is streaming its answer.
// The text and reasoning streams and the IPC request/response pair share one
// lock.
func serializeHooks(h agent.Hooks, ioGate sync.Locker) agent.Hooks {
	confirm, write, input := h.Confirm, h.Text, h.Input
	if input != nil {
		h.Input = func(q agent.Question) []string {
			ioGate.Lock()
			defer ioGate.Unlock()
			return input(q)
		}
	}
	if confirm != nil {
		h.Confirm = func(a agent.Approval) agent.Decision {
			ioGate.Lock()
			defer ioGate.Unlock()
			return confirm(a)
		}
	}
	if write != nil {
		h.Text = func(msg string) { ioGate.Lock(); defer ioGate.Unlock(); write(msg) }
	}
	if think := h.Thinking; think != nil {
		h.Thinking = func(msg string) { ioGate.Lock(); defer ioGate.Unlock(); think(msg) }
	}
	if emit := h.Activity; emit != nil {
		h.Activity = func(e activity.Event) { ioGate.Lock(); defer ioGate.Unlock(); emit(e) }
	}
	return h
}

const maxParallelSubagents = 8

type spawnedChild struct {
	done   chan struct{}
	result agent.Child
	err    error
}

type subagentPool struct {
	mu   sync.Mutex
	jobs map[string]*spawnedChild
	sem  chan struct{}
	wg   sync.WaitGroup
	seq  atomic.Int32
}

func newSubagentPool() *subagentPool {
	return &subagentPool{
		jobs: make(map[string]*spawnedChild),
		sem:  make(chan struct{}, maxParallelSubagents),
	}
}

func (p *subagentPool) nextActivityNumber() int {
	return 10000 + int(p.seq.Add(1))
}

func (s *Service) bindDelegation(ctx context.Context, d *dispatch, h agent.Hooks, ioGate sync.Locker) agent.Hooks {
	hooks, _ := s.bindDelegationWithCleanup(ctx, d, h, ioGate)
	return hooks
}

func (s *Service) bindDelegationWithCleanup(ctx context.Context, d *dispatch, h agent.Hooks, ioGate sync.Locker) (agent.Hooks, func()) {
	hooks := serializeHooks(h, ioGate)
	turn, thread := d.outcome.Turn, d.before
	pool := newSubagentPool()
	deliver := agent.Delegate(func(call context.Context, a agent.ToolInput) (agent.Child, error) {
		run, cancel := context.WithCancel(ctx)
		defer cancel()
		stop := context.AfterFunc(call, cancel)
		defer stop()
		if call.Err() != nil {
			return agent.Child{}, call.Err()
		}
		switch a.Op {
		case "steps":
			return emitStepsActivity(run, hooks, a.Steps)
		case "spawn":
			return s.spawnSubagent(ctx, run, pool, turn, thread, hooks, a)
		case "wait":
			return pool.waitSubagents(run, a.Threads)
		default:
			return s.delegateWithSeq(run, pool.nextActivityNumber(), turn, thread, hooks, a)
		}
	})
	d.request.Delegate = &deliver
	return hooks, func() { pool.wg.Wait() }
}

// capChildPermission enforces t3code SUB-05: a delegated child never receives
// a stronger permission mode than its parent turn, and downgrades to Default
// when the child provider does not support the parent's exact mode.
func capChildPermission(parent policy.Permission, childProvider string) policy.Permission {
	if parent == "" || parent == policy.Default {
		return ""
	}
	if parent.Validate(childProvider) == nil {
		return parent
	}
	return ""
}

// Derive the exact submission and the approval shown to the user together.
// Neither the parent prompt nor elevated permissions beyond the parent are
// copied to the child.
func planChild(parent domain.Turn, t domain.Thread, a agent.ToolInput) (Submit, agent.Approval, error) {
	if !a.CanDelegate(parent.At.Tools.Targets) || domain.ValidatePrompt(a.Task) != nil {
		return Submit{}, agent.Approval{}, ErrToolDenied
	}
	provider, model, _ := strings.Cut(a.Target, "/")
	isolated := a.Worktree || t.Workspace.Captures()
	if isolated && t.Workspace.Scratch {
		return Submit{}, agent.Approval{}, errors.New("scratch cannot be forked as a Git worktree")
	}
	// Identical tool retries in the same parent run use the same receipt.
	var digest [32]byte
	if a.Effort == "" {
		digest = sha256.Sum256(fmt.Appendf(nil, "%s\x00%s\x00%t\x00%s", parent.Key, a.Target, isolated, a.Task))
	} else {
		digest = sha256.Sum256(fmt.Appendf(nil, "%s\x00%s\x00%t\x00%s\x00%s", parent.Key, a.Target, isolated, a.Task, a.Effort))
	}
	id := "child-" + hex.EncodeToString(digest[:16])
	dir := t.Dir()
	base := ""
	if isolated {
		base = t.Workspace.Branch
		dir = "new Git worktree from " + t.Project
	}
	action := fmt.Sprintf("delegate_task %s [%s]", a.Target, id)
	var perm policy.Permission
	if parent.At.Tools.AutoDelegate {
		perm = capChildPermission(parent.At.Permission, provider)
	}
	child := Submit{Parent: t.ID, Key: id, Provider: provider, Model: model, Effort: a.Effort, Permission: perm, Text: a.Task, SkipMemory: true, Worktree: isolated, Base: base}
	return child, agent.Approval{Run: parent.Key, Action: action, Details: dir + "\n" + a.Task}, nil
}

func childHooks(h agent.Hooks, approval agent.Approval) agent.Hooks {
	return childHooksFor(h, approval, 0, "")
}

func childHooksFor(h agent.Hooks, approval agent.Approval, parentNum int, target string) agent.Hooks {
	hooks := agent.Hooks{
		Details: h.Details,
		Input: func(q agent.Question) []string {
			q.Run, q.Origin = approval.Run, approval.Action+" / "+q.Origin
			return h.Answer(q)
		},
		Confirm: func(q agent.Approval) agent.Decision {
			q.Run, q.Action = approval.Run, approval.Action+" / "+q.Action
			return h.Review(q)
		},
	}
	if h.Activity != nil && parentNum > 0 {
		var relay *childThoughtRelay
		if h.Details {
			relay = newChildThoughtRelay(parentNum, target, h.Activity)
			hooks.Thinking = relay.think
			hooks.Text = func(string) { relay.flush() }
		}
		hooks.Activity = func(e activity.Event) {
			if e.Delta {
				return
			}
			if relay != nil {
				relay.flush()
			}
			e.Parent = parentNum
			e.Agent = target
			e.Item.Number = parentNum*1000 + e.Item.Number
			h.Activity(e)
		}
	}
	return hooks
}

// flushChildThoughts relays reasoning that an interrupted or failed child left
// without a final newline. Any text, even empty, ends the pending line.
func flushChildThoughts(h agent.Hooks) {
	if h.Text != nil {
		h.Text("")
	}
}

const maxChildThoughtBuffer = 4096

// childThoughtRelay turns a subagent's streaming thinking deltas into ordered,
// line-oriented transient activity events so the parent terminal can show
// every reasoning line of each delegated agent in full.
type childThoughtRelay struct {
	mu        sync.Mutex
	parentNum int
	target    string
	emit      func(activity.Event)
	buf       strings.Builder
	last      string
}

func newChildThoughtRelay(parentNum int, target string, emit func(activity.Event)) *childThoughtRelay {
	return &childThoughtRelay{parentNum: parentNum, target: target, emit: emit}
}

func (r *childThoughtRelay) think(delta string) {
	if delta == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.buf.WriteString(delta)
	s := r.buf.String()
	for {
		if idx := strings.IndexByte(s, '\n'); idx >= 0 {
			r.emitLineLocked(s[:idx])
			s = s[idx+1:]
			continue
		}
		if len(s) >= maxChildThoughtBuffer {
			chunk := textPrefix(s, maxChildThoughtBuffer)
			if len(chunk) == 0 {
				chunk = s[:maxChildThoughtBuffer]
			}
			r.emitLineLocked(chunk)
			s = s[len(chunk):]
			continue
		}
		break
	}
	r.buf.Reset()
	if s != "" {
		r.buf.WriteString(s)
	}
}

func (r *childThoughtRelay) flush() {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.buf.String()
	r.buf.Reset()
	r.emitLineLocked(s)
	// The same words after a tool call are new reasoning, not a repeat.
	r.last = ""
}

func (r *childThoughtRelay) emitLineLocked(raw string) {
	line := cleanThoughtLine(raw)
	if line == "" || line == r.last {
		return
	}
	r.last = line
	r.emit(activity.Event{
		Item:   activity.Item{Number: r.parentNum*1000 + 999, Kind: activity.Other, State: activity.Running},
		Tool:   "thinking",
		Parent: r.parentNum,
		Agent:  r.target,
		Delta:  true,
		Output: line,
	})
}

func cleanThoughtLine(line string) string {
	s := strings.TrimSpace(line)
	// Drop only heading marks. A leading "-" can be a sign or a list item.
	if t := strings.TrimLeft(s, "#"); t == "" || t[0] == ' ' {
		s = t
	}
	s = strings.ReplaceAll(s, "**", "")
	s = strings.ReplaceAll(s, "`", "")
	return strings.Join(strings.Fields(s), " ")
}

func delegateSummary(a agent.ToolInput) string {
	label := a.Target
	if a.Effort != "" {
		label += " [" + string(a.Effort) + "]"
	}
	brief := strings.Join(strings.Fields(a.Task), " ")
	if len(brief) > 48 {
		brief = textPrefix(brief, 48) + "…"
	}
	if brief != "" {
		label += " · " + brief
	}
	return label
}

const stepsActivityNumber = 9999

func emitStepsActivity(ctx context.Context, h agent.Hooks, raw []activity.Step) (agent.Child, error) {
	if ctx.Err() != nil {
		return agent.Child{}, ErrToolDenied
	}
	steps, ok := activity.ValidateSteps(raw)
	if !ok {
		return agent.Child{}, ErrToolDenied
	}
	if h.Activity != nil {
		h.Activity(activity.Event{
			Item:   activity.Item{Number: stepsActivityNumber, Kind: activity.Other, State: activity.Running},
			Tool:   "update_steps",
			Delta:  true,
			Output: activity.EncodeSteps(steps),
		})
	}
	return agent.Child{Status: "ok"}, nil
}

func emitDelegateActivity(h agent.Hooks, num int, state activity.State, summary string) {
	if h.Activity == nil {
		return
	}
	h.Activity(activity.Event{
		Item:  activity.Item{Number: num, Kind: activity.Delegate, State: state},
		Input: summary,
	})
}

func turnActivityState(status domain.Status) activity.State {
	switch status {
	case domain.Completed:
		return activity.Completed
	case domain.Interrupted:
		return activity.Interrupted
	default:
		return activity.Failed
	}
}

func (s *Service) authorizeChild(ctx context.Context, parent domain.Turn, t domain.Thread, h agent.Hooks, a agent.ToolInput) (Submit, agent.Approval, error) {
	if ctx.Err() != nil {
		return Submit{}, agent.Approval{}, ErrToolDenied
	}
	child, approval, err := planChild(parent, t, a)
	if err != nil {
		return Submit{}, agent.Approval{}, err
	}
	if !parent.At.Tools.AutoDelegate {
		if !h.Review(approval).Allow || ctx.Err() != nil {
			return Submit{}, agent.Approval{}, ErrToolDenied
		}
	}
	return child, approval, nil
}

func (s *Service) delegate(ctx context.Context, parent domain.Turn, t domain.Thread, h agent.Hooks, a agent.ToolInput) (agent.Child, error) {
	return s.delegateWithSeq(ctx, 10001, parent, t, h, a)
}

func (s *Service) delegateWithSeq(ctx context.Context, num int, parent domain.Turn, t domain.Thread, h agent.Hooks, a agent.ToolInput) (agent.Child, error) {
	child, approval, err := s.authorizeChild(ctx, parent, t, h, a)
	if err != nil {
		return agent.Child{}, err
	}
	summary := delegateSummary(a)
	emitDelegateActivity(h, num, activity.Running, summary)
	hooks := childHooksFor(h, approval, num, a.Target)
	result, err := s.send(ctx, child, hooks, "", domain.Effect{Thread: t.ID, Key: parent.Key})
	flushChildThoughts(hooks)
	if err != nil {
		emitDelegateActivity(h, num, activity.Failed, summary)
		if stop, ok := errors.AsType[*agent.StopLimit](err); ok {
			return agent.Child{Status: "failed", Limit: stop.Kind}, nil
		}
		return agent.Child{}, err
	}
	emitDelegateActivity(h, num, turnActivityState(result.Turn.Status), summary)
	return childResult(result.Turn), nil
}

func (s *Service) spawnSubagent(parentCtx, callCtx context.Context, pool *subagentPool, parent domain.Turn, t domain.Thread, h agent.Hooks, a agent.ToolInput) (agent.Child, error) {
	child, approval, err := s.authorizeChild(callCtx, parent, t, h, a)
	if err != nil {
		return agent.Child{}, err
	}
	pool.mu.Lock()
	if existing, ok := pool.jobs[child.Key]; ok {
		pool.mu.Unlock()
		select {
		case <-existing.done:
			if existing.err != nil {
				return agent.Child{}, existing.err
			}
			return existing.result, nil
		default:
			return agent.Child{Thread: child.Key, Status: "running"}, nil
		}
	}
	select {
	case pool.sem <- struct{}{}:
	default:
		pool.mu.Unlock()
		return agent.Child{}, ErrToolDenied
	}
	job := &spawnedChild{done: make(chan struct{})}
	pool.jobs[child.Key] = job
	num := pool.nextActivityNumber()
	summary := delegateSummary(a)
	pool.wg.Add(1)
	pool.mu.Unlock()

	emitDelegateActivity(h, num, activity.Running, summary)
	go func() {
		defer pool.wg.Done()
		defer close(job.done)
		// A waiter may immediately use the slot released by this child.
		defer func() { <-pool.sem }()
		hooks := childHooksFor(h, approval, num, a.Target)
		result, runErr := s.send(parentCtx, child, hooks, "", domain.Effect{Thread: t.ID, Key: parent.Key})
		flushChildThoughts(hooks)
		if runErr != nil {
			if stop, ok := errors.AsType[*agent.StopLimit](runErr); ok {
				job.result = agent.Child{Thread: child.Key, Status: "failed", Limit: stop.Kind}
			} else {
				job.err = runErr
			}
			emitDelegateActivity(h, num, activity.Failed, summary)
			return
		}
		job.result = childResult(result.Turn)
		emitDelegateActivity(h, num, turnActivityState(result.Turn.Status), summary)
	}()
	return agent.Child{Thread: child.Key, Status: "running"}, nil
}

// Release the serial MCP connection periodically so other calls can proceed
// even when some children are still working. The pool outlives each wait.
const subagentWaitTimeout = 30 * time.Second

func (p *subagentPool) waitSubagents(ctx context.Context, threads []string) (agent.Child, error) {
	return p.waitSubagentsFor(ctx, threads, subagentWaitTimeout)
}

func (p *subagentPool) waitSubagentsFor(ctx context.Context, threads []string, limit time.Duration) (agent.Child, error) {
	jobs := make([]*spawnedChild, len(threads))
	p.mu.Lock()
	for i, id := range threads {
		job, ok := p.jobs[id]
		if !ok {
			p.mu.Unlock()
			return agent.Child{}, ErrToolDenied
		}
		jobs[i] = job
	}
	p.mu.Unlock()

	// If the caller has an earlier or equal deadline, use its cancellation
	// only. Two timers at the same deadline would race to determine status.
	var timeout <-chan time.Time
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > limit {
		timer := time.NewTimer(limit)
		defer timer.Stop()
		timeout = timer.C
	}
wait:
	for _, job := range jobs {
		select {
		case <-job.done:
		case <-ctx.Done():
			return agent.Child{}, ctx.Err()
		case <-timeout:
			break wait
		}
	}
	if err := ctx.Err(); err != nil {
		return agent.Child{}, err
	}

	// A later child can finish while we wait on an earlier one. Only
	// inspect each job's result after observing its closed done channel.
	children := make([]agent.Child, len(jobs))
	status := "completed"
	for i, job := range jobs {
		select {
		case <-job.done:
			children[i] = job.result
			if job.err != nil {
				children[i] = agent.Child{Thread: threads[i], Status: "failed"}
			}
			if children[i].Status != "completed" && status != "running" {
				status = "partial"
			}
		default:
			status = "running"
			children[i] = agent.Child{Thread: threads[i], Status: "running"}
		}
	}
	return agent.Child{Status: status, Children: children}, nil
}

func childResult(v domain.Turn) agent.Child {
	body := textPrefix(v.Reply.Text, 32*1024)
	result := agent.Child{Thread: v.At.Thread, Status: string(v.Status), Text: body, Truncated: len(body) != len(v.Reply.Text)}
	if l := v.Reply.Usage.Limit; l != nil {
		result.Limit = l.Kind
	}
	return result
}
