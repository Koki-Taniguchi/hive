package usecase

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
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

// hookGate calls the hooks of one turn one at a time. While the user has yet to
// answer, it holds the output back instead of blocking the agents that wrote it.
type hookGate struct {
	prompt sync.Mutex // held for one question at a time
	mu     sync.Mutex
	asking bool
	held   []func()
}

func (g *hookGate) emit(output func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.asking {
		g.held = append(g.held, output)
		return
	}
	output()
}

func (g *hookGate) ask(question func()) {
	g.prompt.Lock()
	defer g.prompt.Unlock()
	g.mu.Lock()
	g.asking = true
	g.mu.Unlock()
	question()
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, output := range g.held {
		output()
	}
	g.held, g.asking = nil, false
}

// MCP requests may arrive while the native CLI is streaming its answer, and
// subagents and the goal planner report at any time.
func serializeHooks(h agent.Hooks) agent.Hooks {
	gate := new(hookGate)
	if input := h.Input; input != nil {
		h.Input = func(q agent.Question) (values []string) {
			gate.ask(func() { values = input(q) })
			return values
		}
	}
	if confirm := h.Confirm; confirm != nil {
		h.Confirm = func(a agent.Approval) (d agent.Decision) {
			gate.ask(func() { d = confirm(a) })
			return d
		}
	}
	for _, f := range []*func(string){&h.Text, &h.Thinking, &h.Narration} {
		if write := *f; write != nil {
			*f = func(msg string) { gate.emit(func() { write(msg) }) }
		}
	}
	if emit := h.Activity; emit != nil {
		h.Activity = func(e activity.Event) { gate.emit(func() { emit(e) }) }
	}
	if goal := h.Goal; goal != nil {
		h.Goal = func(notice, reason string, revision uint64) {
			gate.emit(func() { goal(notice, reason, revision) })
		}
	}
	return h
}

const maxParallelSubagents = 8

const ownedByAnother = "a running child already owns one of these paths"

// staleStepCalls is how many tool calls an unchanged step list may cover.
const staleStepCalls = 25

type spawnedChild struct {
	done         chan struct{}
	result       agent.Child
	err          error
	ownedPaths   []string
	active       bool
	actualThread string
	activityNum  int
}

type subagentPool struct {
	mu       sync.Mutex
	mergeMu  sync.Mutex
	jobs     map[string]*spawnedChild
	reserved map[int][]string
	sem      chan struct{}
	wg       sync.WaitGroup
	seq      atomic.Int32
	notify   chan struct{}
}

func newSubagentPool() *subagentPool {
	return &subagentPool{
		jobs:     make(map[string]*spawnedChild),
		reserved: make(map[int][]string),
		sem:      make(chan struct{}, maxParallelSubagents),
		notify:   make(chan struct{}, 1),
	}
}

func (p *subagentPool) signalDone() {
	select {
	case p.notify <- struct{}{}:
	default:
	}
}

func (p *subagentPool) hasOverlapLocked(paths []string) bool {
	if len(paths) == 0 {
		return false
	}
	for _, job := range p.jobs {
		if job.active && agent.PathSetsOverlap(job.ownedPaths, paths) {
			return true
		}
	}
	for _, owned := range p.reserved {
		if agent.PathSetsOverlap(owned, paths) {
			return true
		}
	}
	return false
}

func (p *subagentPool) nextActivityNumber() int {
	return 10000 + int(p.seq.Add(1))
}

func (s *Service) bindDelegation(ctx context.Context, d *dispatch, h agent.Hooks) agent.Hooks {
	hooks, _ := s.bindDelegationWithCleanup(ctx, d, h)
	return hooks
}

func (s *Service) bindDelegationWithCleanup(ctx context.Context, d *dispatch, h agent.Hooks) (agent.Hooks, func()) {
	hooks := h
	turn, thread := d.outcome.Turn, d.before
	pool := newSubagentPool()
	var sinceSteps atomic.Int32
	if observe := hooks.Activity; observe != nil {
		hooks.Activity = func(e activity.Event) {
			if e.Parent == 0 && !e.Delta && e.Item.Kind != activity.Delegate && e.Item.State == activity.Running {
				sinceSteps.Add(1)
			}
			observe(e)
		}
	}
	// Only a tool result can reach the agent during its turn.
	remind := func(c agent.Child, err error) (agent.Child, error) {
		if n := sinceSteps.Load(); err == nil && n >= staleStepCalls {
			c.Notice = fmt.Sprintf("The step list is %d tool calls old. Call update_steps with the current state now.", n)
		}
		return c, err
	}
	// Keep only the last validated checklist for this invocation, independent
	// of the provider context. Relay requests may arrive concurrently.
	var stepsMu sync.Mutex
	var previous []activity.Step
	deliver := agent.Delegate(func(call context.Context, a agent.ToolInput) (agent.Child, error) {
		run, cancel := context.WithCancel(ctx)
		defer cancel()
		stop := context.AfterFunc(call, cancel)
		defer stop()
		if call.Err() != nil {
			return agent.Child{}, call.Err()
		}
		// Shadow checks need a live checklist even on MCP-only turns. Their
		// relay has no authority to create or control child agents.
		if a.Op == "service_tools" || a.Op == "service_call" {
			return remind(s.useService(run, d.services, turn.Key, hooks, a))
		}
		if turn.At.Tools.Targets == "" && a.Op != "steps" {
			return agent.Child{}, ErrToolDenied
		}
		switch a.Op {
		case "steps":
			current, ok := activity.ValidateSteps(a.Steps)
			if !ok {
				return agent.Child{}, ErrToolDenied
			}
			stepsMu.Lock()
			defer stepsMu.Unlock()
			sinceSteps.Store(0)
			var gap string
			var warnings []string
			if turn.Shadow {
				goal := thread.Goal
				// The opening plan can set the goal after the run starts.
				_ = s.Tx.RunReadOnly(run, func(r tx.ReadOnlyTx) error {
					current, ok, err := s.Threads.Thread(run, r, turn.At.Thread)
					if err == nil && ok {
						goal = current.Goal
					}
					return err
				})
				if goal == "" && !turn.RanShell {
					goal = turn.Prompt
				}
				if goal != "" {
					warnings = stepWarnings(boundGoal(goal), current)
				}
				gap = activity.StepGap(previous, current)
				if gap != "" {
					warnings = append(warnings, gap)
				}
				previous = current
			}
			if run.Err() != nil {
				return agent.Child{}, ErrToolDenied
			}
			if hooks.Activity != nil {
				hooks.Activity(activity.Event{
					Item: activity.Item{Number: stepsActivityNumber, Kind: activity.Other, State: activity.Running},
					Tool: "update_steps", Delta: true, Output: activity.EncodeSteps(current),
					StepWarnings: strings.Join(warnings, "\n"),
				})
			}
			return agent.Child{Status: "ok", Text: gap}, nil
		case "spawn":
			return remind(s.spawnSubagent(ctx, run, pool, turn, thread, hooks, a))
		case "wait":
			return remind(pool.waitSubagentsWithMode(run, a.Threads, a.Mode))
		case "merge":
			return remind(s.mergeSubagent(run, pool, turn, thread, hooks, a))
		default:
			return remind(s.delegateWithSeq(run, pool, pool.nextActivityNumber(), turn, thread, hooks, a))
		}
	})
	d.request.Delegate = &deliver
	return hooks, func() { pool.wg.Wait() }
}

// capChildPermission enforces t3code SUB-05 and read-only role boundaries.
func capChildPermission(parent policy.Permission, childProvider string, readOnly bool) policy.Permission {
	return policy.CapChildPermission(true, parent, childProvider, readOnly)
}

// resolveChildRole selects the target, effort, and role metadata for a
// delegated child. Passing role resolves from the project's team roster and
// allows automatic fallback on quota/availability limits; explicit target still
// works alone or paired with role.
func (s *Service) resolveChildRole(ctx context.Context, parent domain.Turn, t domain.Thread, a agent.ToolInput) ([]agent.ToolInput, domain.RoleSpec, error) {
	if a.Role == "" {
		return []agent.ToolInput{a}, domain.RoleSpec{}, nil
	}
	if !parent.At.Tools.AutoDelegate {
		return nil, domain.RoleSpec{}, ErrToolDenied
	}
	settings, _ := s.settings()
	roles := settings.Team(t.Project)
	role, ok := domain.RoleByID(roles, a.Role)
	if !ok || domain.IsInternalRole(role.ID) {
		return nil, domain.RoleSpec{}, refuse("there is no role %q to delegate to", a.Role)
	}
	if a.Target != "" {
		resolved := a
		if resolved.Effort == "" {
			for _, m := range append([]domain.MemberSpec{role.Primary}, role.Fallback...) {
				if m.Target() == resolved.Target {
					resolved.Effort = m.Effort
					break
				}
			}
		}
		return []agent.ToolInput{resolved}, role, nil
	}
	allowed := strings.Split(parent.At.Tools.Targets, ",")
	var candidates []agent.ToolInput
	seen := make(map[string]bool)
	for _, m := range append([]domain.MemberSpec{role.Primary}, role.Fallback...) {
		target := m.Target()
		if seen[target] || !slices.Contains(allowed, target) {
			continue
		}
		if settings.Choose(t.Project, policy.CanonicalProvider(m.Provider)).Disabled {
			continue
		}
		seen[target] = true
		cand := a
		cand.Target = target
		if cand.Effort == "" {
			cand.Effort = m.Effort
		} else if cand.Effort.ValidateFor(policy.CanonicalProvider(m.Provider)) != nil {
			cand.Effort = m.Effort
		}
		candidates = append(candidates, cand)
	}
	if len(candidates) == 0 {
		return nil, domain.RoleSpec{}, refuse("no model of the role %s is available in this turn", role.ID)
	}
	return candidates, role, nil
}

// Derive the exact submission and the approval shown to the user together.
// Neither the parent prompt nor elevated permissions beyond the parent are
// copied to the child.
func planChild(parent domain.Turn, t domain.Thread, a agent.ToolInput) (Submit, agent.Approval, error) {
	return planChildWithRole(parent, t, a, domain.RoleSpec{})
}

func planChildWithRole(parent domain.Turn, t domain.Thread, a agent.ToolInput, role domain.RoleSpec) (Submit, agent.Approval, error) {
	if a.Target == "" || !a.CanDelegate(parent.At.Tools.Targets) || domain.ValidatePrompt(a.Task) != nil {
		return Submit{}, agent.Approval{}, ErrToolDenied
	}
	provider, model, _ := strings.Cut(a.Target, "/")
	isolated := a.Worktree || t.Workspace.Captures()
	if isolated && t.Workspace.Scratch {
		return Submit{}, agent.Approval{}, errors.New("scratch cannot be forked as a Git worktree")
	}
	normPaths, _ := agent.NormalizeOwnedPaths(a.Paths)
	// Identical tool retries in the same parent run use the same receipt.
	var digest [32]byte
	pathSuffix := ""
	if len(normPaths) > 0 {
		pathSuffix = "\x00" + strings.Join(normPaths, ",")
	}
	if a.Effort == "" && role.ID == "" {
		digest = sha256.Sum256(fmt.Appendf(nil, "%s\x00%s\x00%t\x00%s%s", parent.Key, a.Target, isolated, a.Task, pathSuffix))
	} else if role.ID == "" {
		digest = sha256.Sum256(fmt.Appendf(nil, "%s\x00%s\x00%t\x00%s\x00%s%s", parent.Key, a.Target, isolated, a.Task, a.Effort, pathSuffix))
	} else {
		digest = sha256.Sum256(fmt.Appendf(nil, "%s\x00%s\x00%s\x00%t\x00%s\x00%s%s", parent.Key, role.ID, a.Target, isolated, a.Task, a.Effort, pathSuffix))
	}
	id := "child-" + hex.EncodeToString(digest[:16])
	dir := t.Dir()
	base := ""
	if isolated {
		base = t.Workspace.Branch
		dir = "new Git worktree from " + t.Project
	}
	action := fmt.Sprintf("delegate_task %s [%s]", a.Target, id)
	perm := policy.CapChildPermission(parent.At.Tools.AutoDelegate, parent.At.Permission, provider, role.ReadOnly)
	taskText := a.Task
	if len(normPaths) > 0 {
		taskText = fmt.Sprintf("Owned paths (modify only files within these paths): %s\n\n%s", strings.Join(normPaths, ", "), taskText)
	}
	child := Submit{
		Parent:           t.ID,
		Key:              id,
		Provider:         provider,
		Model:            model,
		Effort:           a.Effort,
		Permission:       perm,
		ReadOnly:         role.ReadOnly,
		RoleInstructions: role.Instructions,
		Text:             taskText,
		SkipMemory:       true,
		Worktree:         isolated,
		Base:             base,
	}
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
			hooks.Thinking, hooks.Narration = relay.think, relay.narrate
			hooks.Text = func(string) { relay.flush() }
		}
		hooks.Activity = func(e activity.Event) {
			if e.Delta && !e.Reconnecting() {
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
			r.emitLineLocked(s[:idx], false)
			s = s[idx+1:]
			continue
		}
		if len(s) >= maxChildThoughtBuffer {
			chunk := textPrefix(s, maxChildThoughtBuffer)
			if len(chunk) == 0 {
				chunk = s[:maxChildThoughtBuffer]
			}
			r.emitLineLocked(chunk, false)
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
	r.emitLineLocked(s, false)
	// The same words after a tool call are new reasoning, not a repeat.
	r.last = ""
}

func (r *childThoughtRelay) narrate(text string) {
	r.flush()
	r.mu.Lock()
	defer r.mu.Unlock()
	for line := range strings.Lines(text) {
		r.emitLineLocked(line, true)
	}
	r.last = ""
}

func (r *childThoughtRelay) emitLineLocked(raw string, narration bool) {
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

		Narration: narration,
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
	var prefix string
	norm, _ := agent.NormalizeOwnedPaths(a.Paths)
	switch {
	case a.Role != "" && len(norm) > 0:
		p := norm[0]
		if len(norm) > 1 {
			p += fmt.Sprintf(",+%d", len(norm)-1)
		}
		prefix = "[" + a.Role + ":" + p + "] "
	case a.Role != "":
		prefix = "[" + a.Role + "] "
	case len(norm) > 0:
		p := norm[0]
		if len(norm) > 1 {
			p += fmt.Sprintf(",+%d", len(norm)-1)
		}
		prefix = "[" + p + "] "
	}
	label := prefix + a.Target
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

func emitDelegateActivity(h agent.Hooks, num int, state activity.State, summary string) {
	emitDelegateActivityWithOutput(h, num, state, summary, "")
}

func emitDelegateActivityWithOutput(h agent.Hooks, num int, state activity.State, summary, output string) {
	if h.Activity == nil {
		return
	}
	h.Activity(activity.Event{
		Item:   activity.Item{Number: num, Kind: activity.Delegate, State: state},
		Input:  summary,
		Output: output,
	})
}

func emitDelegateFallback(h agent.Hooks, num int, fromTarget, toTarget string) {
	if h.Activity == nil {
		return
	}
	h.Activity(activity.Event{
		Item:   activity.Item{Number: num, Kind: activity.Delegate, State: activity.Running},
		Tool:   "delegate_fallback",
		Delta:  true,
		Output: fromTarget + " -> " + toTarget,
	})
}

func formatWorktreeMetaOutput(c agent.Child) string {
	var parts []string
	if len(c.ChangedFiles) == 1 {
		parts = append(parts, "+1 file")
	} else if len(c.ChangedFiles) > 1 {
		parts = append(parts, fmt.Sprintf("+%d files", len(c.ChangedFiles)))
	}
	if len(c.OutOfScope) > 0 {
		parts = append(parts, "out of scope: "+strings.Join(c.OutOfScope, ", "))
	}
	return strings.Join(parts, " · ")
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

func (s *Service) authorizeChild(ctx context.Context, parent domain.Turn, t domain.Thread, h agent.Hooks, a agent.ToolInput, role domain.RoleSpec) (Submit, agent.Approval, error) {
	if ctx.Err() != nil {
		return Submit{}, agent.Approval{}, ErrToolDenied
	}
	child, approval, err := planChildWithRole(parent, t, a, role)
	if err != nil {
		return Submit{}, agent.Approval{}, err
	}
	if !parent.At.Tools.AutoDelegate {
		if !h.Review(approval).Allow || ctx.Err() != nil {
			return Submit{}, agent.Approval{}, ErrToolDenied
		}
	}
	return s.copyForReview(ctx, parent, t, child, role), approval, nil
}

const reviewCopyNote = `The working directory is a disposable copy of %[1]s, including its uncommitted changes, so builds and tests may write there and in $TMPDIR. The home directory is read-only: point caches into $TMPDIR, for example GOCACHE="${TMPDIR:-/tmp}/go-build" for Go. The copy is deleted when you finish: report findings and do not fix them. Git metadata, the network and local sockets are blocked, so report checks that need them as not run, not as findings. Ignored files such as dependencies and untracked files over 32 MiB are not copied; link or read them from %[1]s if a check needs them.`

// Codex blocks every write in its read-only sandbox, so a review could not run
// tests. Give it a writable copy of the parent's files instead. Without one the
// child stays read-only.
func (s *Service) copyForReview(ctx context.Context, parent domain.Turn, t domain.Thread, child Submit, role domain.RoleSpec) Submit {
	if role.ID != "review" || !role.ReadOnly || policy.CanonicalProvider(child.Provider) != "codex" ||
		!parent.At.Tools.AutoDelegate || t.Workspace.Scratch || !domain.ValidProject(s.Home) {
		return child
	}
	switch parent.At.Permission {
	case policy.WorkspaceWrite, policy.Auto, policy.Bypass:
	default:
		return child
	}
	copier, canCopy := s.Workspaces.(WorkspaceCopier)
	_, canRemove := s.Workspaces.(WorkspaceRemover)
	if !canCopy || !canRemove || s.mayRun(policy.Target{Provider: child.Provider, Model: child.Model}, policy.WorkspaceWrite) != nil {
		return child
	}
	// A retry must repeat the first submission to get its receipt, even if the
	// parent has committed since then.
	var prior domain.Thread
	var retry bool
	if err := s.Tx.RunReadOnly(ctx, func(r tx.ReadOnlyTx) error {
		var err error
		prior, retry, err = s.Threads.Thread(ctx, r, child.Key)
		return err
	}); err != nil || retry && !isCopy(prior) {
		return child
	}
	base := prior.Workspace.Base
	if !retry {
		var err error
		if base, err = copier.CopyBase(ctx, t.Dir()); err != nil {
			return child
		}
	}
	child.Worktree, child.Base, child.Branch, child.CopyOf = true, base, CopyBranch(child.Key), t.Dir()
	child.Permission, child.ReadOnly = policy.WorkspaceWrite, false
	child.RoleInstructions = strings.TrimSpace(child.RoleInstructions + "\n\n" + fmt.Sprintf(reviewCopyNote, t.Dir()))
	return child
}

func (s *Service) delegate(ctx context.Context, parent domain.Turn, t domain.Thread, h agent.Hooks, a agent.ToolInput) (agent.Child, error) {
	return s.delegateWithSeq(ctx, nil, 10001, parent, t, h, a)
}

func shouldFallbackChild(result Outcome, err error) bool {
	if err != nil {
		if errors.Is(err, agent.ErrNotInstalled) || errors.Is(err, ErrProviderDisabled) {
			return true
		}
		_, ok := errors.AsType[*agent.StopLimit](err)
		return ok
	}
	return result.Turn.Status != domain.Completed && result.Turn.Reply.Usage.Limit != nil
}

func (s *Service) attachWorktreeMeta(ctx context.Context, childThreadID string, ownedPaths []string, res *agent.Child) {
	if s.Workspaces == nil || childThreadID == "" {
		return
	}
	integrator, ok := s.Workspaces.(WorkspaceIntegrator)
	if !ok {
		return
	}
	var childThread domain.Thread
	var turns []domain.Turn
	var found bool
	if err := s.Tx.RunReadOnly(ctx, func(r tx.ReadOnlyTx) error {
		var err error
		if childThread, found, err = s.Threads.Thread(ctx, r, childThreadID); err != nil || !found {
			return err
		}
		turns, err = s.Conversation.History(ctx, r, childThreadID)
		return err
	}); err != nil || !found || childThread.Workspace.Branch == "" || isCopy(childThread) {
		return
	}
	sum, err := integrator.SummarizeWorktree(ctx, fromStart(childThread, turns))
	if err != nil {
		return
	}
	res.Worktree = sum.Worktree
	res.ChangedFiles = sum.ChangedFiles
	res.DiffStat = sum.DiffStat
	res.OutOfScope = agent.OutOfScopePaths(ownedPaths, sum.ChangedFiles)
}

func (s *Service) mergeSubagent(ctx context.Context, pool *subagentPool, parent domain.Turn, t domain.Thread, h agent.Hooks, a agent.ToolInput) (agent.Child, error) {
	if !a.CanMerge() || s.Workspaces == nil {
		return agent.Child{}, ErrToolDenied
	}
	integrator, ok := s.Workspaces.(WorkspaceIntegrator)
	if !ok {
		return agent.Child{}, ErrToolDenied
	}
	targetThreadID := a.Thread
	var workerNum int
	pool.mu.Lock()
	if job, ok := pool.jobs[a.Thread]; ok {
		if job.actualThread != "" {
			targetThreadID = job.actualThread
		}
		workerNum = job.activityNum
	}
	pool.mu.Unlock()
	// Ensure the child thread belongs to this parent turn and is no longer running.
	var childThread domain.Thread
	var turns []domain.Turn
	var found bool
	if err := s.Tx.RunReadOnly(ctx, func(r tx.ReadOnlyTx) error {
		var err error
		childThread, found, err = s.Threads.Thread(ctx, r, targetThreadID)
		if err != nil || !found {
			return err
		}
		turns, err = s.Conversation.History(ctx, r, targetThreadID)
		return err
	}); err != nil {
		return agent.Child{}, err
	}
	if !found || childThread.Parent != parent.At.Thread || childThread.DelegatedBy != parent.Key || childThread.Active != "" {
		return agent.Child{}, ErrToolDenied
	}
	if childThread.Workspace.Branch == "" || childThread.Workspace.Directory == "" {
		return agent.Child{}, ErrToolDenied
	}
	if isCopy(childThread) {
		return agent.Child{}, refuse("a review only had a disposable copy, there is nothing to merge")
	}
	if len(turns) == 0 || turns[len(turns)-1].Status != domain.Completed {
		status := domain.Status("unknown")
		if len(turns) > 0 {
			status = turns[len(turns)-1].Status
		}
		return agent.Child{}, refuse("cannot merge child with status %s", status)
	}
	pool.mergeMu.Lock()
	defer pool.mergeMu.Unlock()

	mergeNum := pool.nextActivityNumber()
	res, err := integrator.MergeWorktree(ctx, t.Dir(), fromStart(childThread, turns))
	if err != nil {
		if len(res.Conflicts) > 0 {
			if h.Activity != nil {
				h.Activity(activity.Event{
					Item:   activity.Item{Number: mergeNum, Kind: activity.Other, State: activity.Failed},
					Tool:   "merge_agent",
					Parent: workerNum,
					Input:  a.Thread,
					Output: "conflict: " + strings.Join(res.Conflicts, ", "),
				})
			}
			return agent.Child{
				Thread:    a.Thread,
				Status:    "conflict",
				Worktree:  childThread.Workspace.Directory,
				Conflicts: res.Conflicts,
				DiffStat:  res.DiffStat,
			}, nil
		}
		return agent.Child{}, err
	}
	cleaned := false
	if a.Cleanup {
		if remover, ok := s.Workspaces.(WorkspaceRemover); ok {
			if remover.Remove(ctx, childThread) == nil {
				cleaned = true
			}
		}
	}
	if h.Activity != nil {
		msg := fmt.Sprintf("merged %d files", len(res.MergedFiles))
		if len(res.MergedFiles) == 1 {
			msg = "merged 1 file"
		}
		if cleaned {
			msg += " · cleaned"
		}
		h.Activity(activity.Event{
			Item:   activity.Item{Number: mergeNum, Kind: activity.Other, State: activity.Completed},
			Tool:   "merge_agent",
			Parent: workerNum,
			Input:  a.Thread,
			Output: msg,
		})
	}
	return agent.Child{
		Thread:      a.Thread,
		Status:      "merged",
		Worktree:    childThread.Workspace.Directory,
		MergedFiles: res.MergedFiles,
		DiffStat:    res.DiffStat,
		CleanedUp:   cleaned,
	}, nil
}

func (s *Service) runChildWithFallback(ctx context.Context, num int, parent domain.Turn, t domain.Thread, h agent.Hooks, candidates []agent.ToolInput, role domain.RoleSpec) (agent.Child, error) {
	for i, cand := range candidates {
		child, approval, err := s.authorizeChild(ctx, parent, t, h, cand, role)
		if err != nil {
			return agent.Child{}, err
		}
		owned, _ := agent.NormalizeOwnedPaths(cand.Paths)
		summary := delegateSummary(cand)
		emitDelegateActivity(h, num, activity.Running, summary)
		hooks := childHooksFor(h, approval, num, cand.Target)
		if role.ReadOnly {
			// Read-only children never receive interactive write/edit approval prompts.
			hooks.Confirm = nil
		}
		result, runErr := s.send(ctx, child, hooks, "", domain.Effect{Thread: t.ID, Key: parent.Key})
		flushChildThoughts(hooks)
		var out agent.Child
		if runErr == nil {
			out = childResult(result.Turn)
			s.attachWorktreeMeta(ctx, out.Thread, owned, &out)
		}
		// Another model would not see the files that this one already changed.
		if i+1 < len(candidates) && len(out.ChangedFiles) == 0 && shouldFallbackChild(result, runErr) && ctx.Err() == nil {
			emitDelegateFallback(h, num, cand.Target, candidates[i+1].Target)
			continue
		}
		if runErr == nil {
			emitDelegateActivityWithOutput(h, num, turnActivityState(result.Turn.Status), summary, formatWorktreeMetaOutput(out))
			return out, nil
		}
		emitDelegateActivity(h, num, activity.Failed, summary)
		if stop, ok := errors.AsType[*agent.StopLimit](runErr); ok {
			return agent.Child{Thread: child.Key, Status: "failed", Limit: stop.Kind}, nil
		}
		return agent.Child{}, runErr
	}
	return agent.Child{}, ErrToolDenied
}

func (s *Service) delegateWithSeq(ctx context.Context, pool *subagentPool, num int, parent domain.Turn, t domain.Thread, h agent.Hooks, a agent.ToolInput) (agent.Child, error) {
	owned, ok := agent.NormalizeOwnedPaths(a.Paths)
	if !ok {
		return agent.Child{}, ErrToolDenied
	}
	candidates, role, err := s.resolveChildRole(ctx, parent, t, a)
	if err != nil {
		return agent.Child{}, err
	}
	if pool != nil && !role.ReadOnly && len(owned) > 0 {
		pool.mu.Lock()
		if pool.hasOverlapLocked(owned) {
			pool.mu.Unlock()
			return agent.Child{}, refuse(ownedByAnother)
		}
		// Hold the path reservation until the synchronous child returns.
		pool.reserved[num] = owned
		pool.mu.Unlock()
		defer func() {
			pool.mu.Lock()
			delete(pool.reserved, num)
			pool.mu.Unlock()
		}()
	}
	return s.runChildWithFallback(ctx, num, parent, t, h, candidates, role)
}

func (s *Service) spawnSubagent(parentCtx, callCtx context.Context, pool *subagentPool, parent domain.Turn, t domain.Thread, h agent.Hooks, a agent.ToolInput) (agent.Child, error) {
	owned, ok := agent.NormalizeOwnedPaths(a.Paths)
	if !ok {
		return agent.Child{}, ErrToolDenied
	}
	candidates, role, err := s.resolveChildRole(callCtx, parent, t, a)
	if err != nil {
		return agent.Child{}, err
	}
	child, approval, err := s.authorizeChild(callCtx, parent, t, h, candidates[0], role)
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
	if !role.ReadOnly && pool.hasOverlapLocked(owned) {
		pool.mu.Unlock()
		return agent.Child{}, refuse(ownedByAnother)
	}
	select {
	case pool.sem <- struct{}{}:
	default:
		pool.mu.Unlock()
		return agent.Child{}, refuse("%d children are already running", maxParallelSubagents)
	}
	num := pool.nextActivityNumber()
	job := &spawnedChild{done: make(chan struct{}), ownedPaths: owned, active: !role.ReadOnly && len(owned) > 0, actualThread: child.Key, activityNum: num}
	pool.jobs[child.Key] = job
	summary := delegateSummary(candidates[0])
	pool.wg.Add(1)
	pool.mu.Unlock()

	emitDelegateActivity(h, num, activity.Running, summary)
	go func() {
		defer pool.wg.Done()
		defer func() {
			pool.mu.Lock()
			job.active = false
			pool.mu.Unlock()
			close(job.done)
			pool.signalDone()
		}()
		// A waiter may immediately use the slot released by this child.
		defer func() { <-pool.sem }()
		hooks := childHooksFor(h, approval, num, candidates[0].Target)
		if role.ReadOnly {
			hooks.Confirm = nil
		}
		result, runErr := s.send(parentCtx, child, hooks, "", domain.Effect{Thread: t.ID, Key: parent.Key})
		flushChildThoughts(hooks)
		var out agent.Child
		if runErr == nil {
			out = childResult(result.Turn)
			s.attachWorktreeMeta(parentCtx, out.Thread, owned, &out)
		}
		if len(candidates) > 1 && len(out.ChangedFiles) == 0 && shouldFallbackChild(result, runErr) && parentCtx.Err() == nil {
			emitDelegateFallback(h, num, candidates[0].Target, candidates[1].Target)
			fbRes, fbErr := s.runChildWithFallback(parentCtx, num, parent, t, h, candidates[1:], role)
			if fbErr != nil {
				job.err = fbErr
			} else {
				pool.mu.Lock()
				if fbRes.Thread != "" {
					job.actualThread = fbRes.Thread
				}
				pool.mu.Unlock()
				fbRes.Thread = child.Key
				job.result = fbRes
			}
			return
		}
		if runErr == nil {
			job.result = out
			emitDelegateActivityWithOutput(h, num, turnActivityState(result.Turn.Status), summary, formatWorktreeMetaOutput(out))
			return
		}
		emitDelegateActivity(h, num, activity.Failed, summary)
		if stop, ok := errors.AsType[*agent.StopLimit](runErr); ok {
			job.result = agent.Child{Thread: child.Key, Status: "failed", Limit: stop.Kind}
		} else {
			job.err = runErr
		}
	}()
	return agent.Child{Thread: child.Key, Status: "running"}, nil
}

// Release the serial MCP connection periodically so other calls can proceed
// even when some children are still working. The pool outlives each wait.
const subagentWaitTimeout = 30 * time.Second

func (p *subagentPool) waitSubagents(ctx context.Context, threads []string) (agent.Child, error) {
	return p.waitSubagentsFor(ctx, threads, subagentWaitTimeout)
}

func (p *subagentPool) waitSubagentsWithMode(ctx context.Context, threads []string, mode string) (agent.Child, error) {
	return p.waitSubagentsForMode(ctx, threads, subagentWaitTimeout, mode)
}

func (p *subagentPool) waitSubagentsFor(ctx context.Context, threads []string, limit time.Duration) (agent.Child, error) {
	return p.waitSubagentsForMode(ctx, threads, limit, "all")
}

func (p *subagentPool) waitSubagentsForMode(ctx context.Context, threads []string, limit time.Duration, mode string) (agent.Child, error) {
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
	if mode == "any" {
		for {
			if ctx.Err() != nil {
				return agent.Child{}, ctx.Err()
			}
			for _, job := range jobs {
				select {
				case <-job.done:
					goto collect
				default:
				}
			}
			select {
			case <-p.notify:
			case <-ctx.Done():
				return agent.Child{}, ctx.Err()
			case <-timeout:
				goto collect
			}
		}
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
collect:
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
