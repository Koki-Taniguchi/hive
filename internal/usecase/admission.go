package usecase

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/catalog"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/history"
	"github.com/Koki-Taniguchi/hive/internal/mention"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/skills"
)

// dispatch contains values read at one snapshot. It never contains a live
// transaction, cursor or reference into a repository's mutable state.
type dispatch struct {
	planner         func(context.Context, domain.Settings, domain.Thread, string) goalDraft
	settings        domain.Settings
	settingsWarning bool
	contextLoader   WorkspaceContext
	selectUpstreams agent.SelectUpstreams
	services        []connectedService
	origin          domain.Effect
	parent          domain.Thread
	receipt         domain.Receipt
	server          string
	before          domain.Thread
	connection      agent.Connection
	request         agent.Request
	outcome         Outcome
	notes, global   map[string]string
	past            []domain.Turn
	window          int
	goal            uint64
	reminder        string
}

func (s *Service) admit(ctx context.Context, r tx.ReadOnlyTx, want domain.Receipt, busy bool) (Outcome, error) {
	rec, seen, err := s.Receipts.Receipt(ctx, r, want.Key)
	if err != nil {
		return Outcome{}, err
	}
	switch policy.Admit(seen, rec == want, busy) {
	case policy.Conflict:
		return Outcome{}, domain.ErrConflict
	case policy.Busy:
		return Outcome{}, domain.ErrBusy
	case policy.Replay:
		x, ok, err := s.Conversation.Turn(ctx, r, want.Key)
		if err != nil {
			return Outcome{}, err
		}
		if !ok || !x.MatchesRequest(want.Thread, want.Key) {
			return Outcome{}, errors.New("receipt has no matching turn")
		}
		return Outcome{Turn: x, Replayed: true}, nil
	}
	return Outcome{}, nil
}

func (s *Service) prepare(ctx context.Context, r tx.ReadOnlyTx, c Submit, held bool, d *dispatch) error {
	var err error
	d.outcome, err = s.admit(ctx, r, d.receipt, !held)
	if err != nil || d.outcome.Replayed {
		return err
	}
	id := d.receipt.Thread
	thread, ok, err := s.Threads.Thread(ctx, r, id)
	if err != nil {
		return err
	}
	if c.Thread == "" {
		if ok {
			return domain.ErrConflict
		}
		thread = domain.Thread{ID: id, Project: c.Project, Epoch: 1, Title: catalog.Title(c.Text)}
		if c.InitialGoal != "" || c.InitialGoalCleared {
			thread.PinGoal(c.InitialGoal)
		}
		if c.Parent != "" {
			if d.origin.Key != "" {
				d.parent, err = childWorkspace(ctx, r, s.Threads, &thread, c, d.origin)
			} else {
				d.parent, err = s.inherit(ctx, r, &thread, c)
			}
			if err != nil {
				return err
			}
		}
		if err := s.planWorkspace(&thread, c); err != nil {
			return err
		}
	} else if !ok {
		return domain.ErrMissing
	}
	if thread.Layout.Section == catalog.Archived {
		return catalog.ErrArchived
	}
	if thread.Active != "" {
		return domain.ErrBusy
	}
	if !c.Files.Matches(thread.Dir()) {
		return mention.ErrDirectory
	}
	d.before = thread
	options, err := s.selectRun(thread, c, d.settings, d.server != "")
	if err != nil {
		return err
	}
	conn, mode, plan := options.connection, options.mode, options.plan
	d.connection = conn
	if err := s.checkChildQuota(ctx, r, d.origin, conn.Target); err != nil {
		return err
	}
	var notes domain.Memory
	if !c.SkipMemory {
		notes, err = s.Memories.Memory(ctx, r, thread.Project)
		if err != nil {
			return err
		}
	}
	var auto uint64
	if !c.IncludeMemory {
		auto = notes.AutoSince
		if auto == 0 {
			notes = domain.Memory{}
		}
	}
	at := thread.Anchor(conn.Target, notes.Revision)
	at.Permission = mode
	tools := c.selectTools(thread, auto, plan, d.selectUpstreams)
	d.services = s.otherServices(tools.connectors, conn.Target.Provider, thread.Project, d.settings)
	if tools.access.Services = serviceNames(d.services); len(d.services) > 0 {
		tools.access.Enabled = true
	}
	tools.access.PR = s.PRTools != nil && tools.access.Enabled
	at.Tools = tools.access
	if c.IncludeGlobal {
		all, err := s.Memories.Memory(ctx, r, domain.GlobalMemory)
		if err != nil {
			return err
		}
		at.GlobalMemory, d.global = all.Revision, all.Notes
	}
	var prev policy.Session
	// Never consult a native checkpoint when restoring a temporary turn.
	// This also covers threads created before temporary sessions became standard.
	if conn.Resumable {
		prev, err = s.Sessions.Session(ctx, r, id, conn.Target)
		if err != nil {
			return err
		}
	}
	// A native session keeps the reminders of its earlier turns. Leave it once
	// the goal changed, was cleared or no longer applies.
	d.goal = thread.ShadowGoal(c.Shadow)
	sized := c
	sized.Text += c.ShellContext
	if d.goal != 0 {
		d.reminder = alignmentReminder(thread.Goal)
		sized.Text = d.reminder + sized.Text
	}
	route, window := sized.selectRoute(at, prev, conn.Resumable && thread.GoalDelivered == d.goal, thread.CompactedThrough != "")
	d.window = window
	d.outcome.Turn = domain.Turn{Shadow: c.Shadow, Plan: plan, Queued: d.server != "", Key: c.Key, At: at, Route: route, Prompt: c.Text, ShellContext: c.ShellContext, RanShell: c.RanShell, Status: domain.Running, ToolWarning: tools.warning}
	d.request = agent.Request{Plan: plan, Permission: mode, Effort: c.Effort, Ephemeral: !conn.Resumable, Upstreams: tools.upstreams, Connectors: tools.connectors[conn.Target.Provider], Access: tools.access, Key: c.Key, Dir: thread.Dir(), Disposable: c.CopyOf != "", Model: conn.Target.Model, Prompt: c.Text}
	if c.Temporary {
		d.request.ReadOnly, d.request.Ephemeral, d.request.Permission = true, true, ""
	}
	if route == policy.Resume {
		d.request.ResumeID = prev.ID
		return nil
	}
	d.notes = notes.Notes
	if route == policy.Handoff {
		d.past, err = s.contextTurns(ctx, r, thread)
	}
	return err
}

// The last capacity applies only to the same CLI, profile and model.
// A fork with no own turns still has inherited history.
func (c Submit) selectRoute(at policy.Anchor, prev policy.Session, resumable, compacted bool) (policy.Route, int) {
	var window int
	if prev.At.Target == at.Target {
		window = prev.Window
	}
	room := window == 0 || prev.Used <= history.Available(window)-len(c.Text)
	route := policy.Select(at, prev, resumable && !compacted && !c.ForceHandoff && room)
	if route == policy.Fresh && at.Prefix != "" {
		route = policy.Handoff
	}
	return route, window
}

// loadWorkspace also tells the CLI which skill folders it may read.
func (d *dispatch) loadWorkspace() (string, []skills.Skill) {
	project := d.before.Project
	if d.before.Workspace.Scratch {
		project = "" // only the user's own skills
	}
	doc, avail := d.contextLoader.LoadWorkspace(project)
	for _, s := range avail {
		if s.Scope == skills.ScopeUser && s.Dir != "" {
			d.request.SkillDirs = append(d.request.SkillDirs, s.Dir)
		}
	}
	return doc, avail
}

// Selecting, escaping and measuring a long history must not block unrelated
// transactions. Drop the large working set before calling the provider.
func (d *dispatch) buildContext(c Submit) error {
	defer func() {
		d.notes, d.global, d.past = nil, nil, nil
	}()
	if d.outcome.Turn.At.Tools.Enabled {
		g := agent.Grant{Run: c.Key, Secret: rand.Text()}
		d.request.Grant = g
		d.outcome.Turn.GrantHash = grantHash(g)
	}
	var guides string
	if c.RoleInstructions != "" {
		guides += c.RoleInstructions + "\n\n"
	}
	if names := d.outcome.Turn.At.Tools.Targets; names != "" {
		if c.TeamGuide != "" {
			guides += c.TeamGuide + "\n\n"
		} else {
			guides += fmt.Sprintf(agent.DelegationGuide, names)
		}
	}
	if d.outcome.Turn.At.Tools.Write {
		guides += agent.MemoryGuide
	}
	guides += serviceGuide(d.outcome.Turn.At.Tools.Services)
	user, project := d.settings.Instructions(d.before.Project)
	d.outcome.Turn.UserInstructions, d.outcome.Turn.ProjectInstructions = user != "", project != ""
	d.outcome.Turn.SettingsWarning = d.settingsWarning
	combinedProject := project
	if d.contextLoader != nil {
		agentsDoc, avail := d.loadWorkspace()
		mentions := guides
		if !c.RanShell { // $name is a variable there
			mentions += d.request.Prompt
		}
		activated := skills.ResolveMentions(mentions, avail)
		var parts []string
		if combinedProject != "" {
			parts = append(parts, combinedProject)
		}
		if agentsDoc != "" {
			parts = append(parts, agentsDoc)
		}
		if cat := skills.RenderCatalog(avail); cat != "" {
			parts = append(parts, cat)
		}
		if act := skills.RenderActivated(activated); act != "" {
			guides += act + "\n\n"
		}
		combinedProject = strings.Join(parts, "\n\n")
	}
	// File bodies and shell output must not participate in skill selection,
	// memory extraction or the saved prompt.
	// The pinned goal is quoted here too, never in the instructions, and the
	// saved prompt stays exactly what the user wrote.
	var guide string
	if c.RanShell {
		guide = agent.ShellGuide // only for this turn, so it is not saved
	}
	d.request.Prompt = d.reminder + d.request.Prompt + guide + c.ShellContext
	if d.request.Plan {
		d.request.Prompt = agent.PlanGuide + d.request.Prompt
	}
	d.request.Instructions = agent.Instructions(user, combinedProject) + guides
	if d.request.ResumeID != "" {
		return nil
	}
	var exchanges []history.Exchange
	for _, v := range d.past {
		// The latest reported capacity for this model still applies without
		// a reusable session. Occupancy does not carry across requests.
		if window := v.Reply.Usage.Window(); d.request.Ephemeral && v.At.Target == d.connection.Target && window != 0 {
			d.window = window
		}
		item := history.Exchange{Files: v.Files, Activity: v.Reply.Activity.Summary(), Imported: v.Route == policy.Imported, User: v.UserText(), Assistant: v.Reply.Text, Outcome: string(v.Status)}
		for _, extra := range v.Steers {
			if extra.Delivery == agent.Accepted || extra.Delivery == agent.Queued {
				item.Steers = append(item.Steers, history.Instruction{Text: extra.Text, Delivery: string(extra.Delivery)})
			}
		}
		exchanges = append(exchanges, item)
	}
	if c.HistoryBudget == 0 {
		c.HistoryBudget = d.settings.Choose(d.before.Project, d.connection.Target.Provider).HistoryBudget
	}
	d.outcome.Turn.Files = c.Files.References()
	in := history.Input{
		Files:         c.Files,
		Prompt:        d.request.Instructions + d.request.Prompt,
		Turns:         exchanges,
		Work:          recentWork(d.past),
		Notes:         d.notes,
		Global:        d.global,
		Window:        d.window,
		Limit:         c.HistoryBudget,
		Automatic:     d.outcome.Turn.At.Tools.AutoSince != 0,
		OptionalNotes: !c.IncludeMemory,
	}
	if key := d.before.CompactedThrough; key != "" {
		in.Compacted = indexOf(d.past, key) + 1
		if in.Compacted == 0 {
			return domain.ErrStale
		}
		in.Summary = d.before.CompactionSummary
	}
	handoff, err := in.Prepare()
	d.outcome.Turn.Compacted = in.Compacted
	d.outcome.Turn.DeferredNotes = handoff.DeferredNotes
	d.outcome.Turn.Unsummarized = handoff.Unsummarized
	d.request.Context = handoff.Context
	d.outcome.Turn.Omitted, d.outcome.Turn.Excerpt = handoff.Omitted, handoff.Excerpt
	return err
}

var ErrProviderDisabled = errors.New("specified CLI is disabled for this project; check userdata/settings.json")

var ErrChanged = errors.New("thread or notes changed while preparing the turn, retry with current state")

// A fork can use an immutable point of a live thread. A delegate can
// only start while the exact parent invocation is still running.
func (d *dispatch) recheckParent(ctx context.Context, r tx.ReadOnlyTx, src threadReader) error {
	if d.parent.ID == "" {
		return nil
	}
	now, ok, err := src.Thread(ctx, r, d.parent.ID)
	if err != nil {
		return err
	}
	if !ok || now.ID != d.parent.ID || now.Project != d.parent.Project || now.Epoch != d.parent.Epoch || now.Layout.Section == catalog.Archived {
		return ErrChanged
	}
	if d.origin.Key != "" && now.Active != d.origin.Key {
		return ErrChanged
	}
	return nil
}

func (s *Service) submit(ctx context.Context, w tx.WritableTx, c Submit, d *dispatch) error {
	id := d.receipt.Thread
	_, busy, err := s.Outbox.FindEffect(ctx, w, id)
	if err != nil {
		return err
	}
	prior, err := s.admit(ctx, w, d.receipt, busy)
	if err != nil {
		return err
	}
	if prior.Replayed {
		d.outcome = prior
		return nil
	}

	// A concurrent configure, clear or note edit must not authorize a prompt
	// built for a different snapshot. No external operation has happened yet.
	current, exists, err := s.Threads.Thread(ctx, w, id)
	if err != nil {
		return err
	}
	if exists != (c.Thread != "") || (exists && current != d.before) {
		return ErrChanged
	}
	if err := d.recheckParent(ctx, w, s.Threads); err != nil {
		return err
	}
	turn := d.outcome.Turn
	thread := d.before
	if c.IncludeMemory || turn.At.Tools.AutoSince != 0 {
		memory, err := s.Memories.Memory(ctx, w, thread.Project)
		if err != nil {
			return err
		}
		if memory.Revision != turn.At.Memory {
			return ErrChanged
		}
	}
	if c.IncludeGlobal {
		all, err := s.Memories.Memory(ctx, w, domain.GlobalMemory)
		if err != nil {
			return err
		}
		if all.Revision != turn.At.GlobalMemory {
			return ErrChanged
		}
	}
	if err := s.claim(ctx, w, c, d.server); err != nil {
		return err
	}
	turn.Started = s.Now().UTC()
	thread.Target = d.connection.Target
	thread.Permission = turn.At.Permission
	thread.Plan = turn.Plan
	thread.Layout = thread.Layout.Wake()
	if c.Temporary {
		thread.Layout.Section = catalog.Archived
	}
	thread.Updated = turn.Started
	thread.LimitedBy = ""
	thread.GoalDelivered = d.goal
	thread.Active = c.Key
	thread.Head++
	if err := s.Threads.SaveThread(ctx, w, thread); err != nil {
		return err
	}
	if err := s.Conversation.SaveTurn(ctx, w, turn); err != nil {
		return err
	}
	if err := s.Receipts.InsertReceipt(ctx, w, d.receipt); err != nil {
		return err
	}
	if err := s.Outbox.Reserve(ctx, w, domain.Effect{Thread: id, Key: c.Key}); err != nil {
		return err
	}
	d.outcome.Turn = turn
	return nil
}
