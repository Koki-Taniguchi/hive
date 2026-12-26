package terminal

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/check"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/shell"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

const commands = `/resume [id|title]   Resume a conversation (--all for other projects)
/clear               Clear screen and start a fresh session
/compact [auto|--boundary] Compact context (auto on|off [50-99], default 80%)
/model [cli/model]   Search all models or update with /model --refresh [cli]
/effort [level]      Select a supported level (default clears the override)
/orch [on|off|mode]  Toggle orchestration (mode supervisor|direct)
/steps               Show current task step progress checklist
/persistent [on|off] Guardian shadow review and goal checks (default on)
/goal                Review the automatic goal (set|check|clear) and changes (accept|reject)
/thinking [on|off]   Toggle live agent reasoning display
/language [code]     Translate live agent reasoning (none to disable)
/team [set|use]      View or edit specialist role roster
/mention path[#L]    Attach file or line range to next prompt
/permissions         View or change permission mode (/auto · /dangerous)
/status              Show active run, workspace, context, and quota
/usage               Token usage and limits (--refresh, --all, --since 7d, --group-by project|session)
/memory              Show project memory notes
/skills [agents]     List Agent Skills (SKILL.md) and AGENTS.md (/skill <name>)
/mcp                 Sign in to, enable or disable MCP servers
/btw [question]      Ask without stopping or steering the turn, or reopen the last answer
/diff [run-id]       Show workspace diff (--path, --search)
/check [on|off]      Configure post-turn hk/command checks
!<command>           Run a local shell command and send its output to the agent
/fork [text]         Fork from current conversation
/rewind <run-id>     Rewind thread to a specific turn
/rename <title>      Rename current conversation
/exit                Quit hive
/help all            Show all commands

While running, Enter queues a message and ↑ edits all queued ones.
After 1s, supported runs receive it live. Use /busy queue to wait until the next turn.
Enter requeues an edit. Esc discards it. Ctrl+C stops and sends the queue.
Drag to copy in supported terminals (HIVE_COPY_ON_SELECT=0 disables it).
`

const moreCommands = `/new [provider]    New conversation       /threads [state]  List threads
/draft save|pop    Stash or restore draft & attachments
/worktree [base]   Dedicated git branch   /scratch          Temp workspace
/history           Full thread history    /context          Active context
/search <query>    Search conversations   /git              Git status
/retitle  /pin  /unpin  /settle  /snooze 30m|reset  /archive  /restore  /undo-state
/memory on|off|list|undo|import           /memory auto on|off
/memory show <name> | search <q> | set <name> <text> | remove <name>
/memory import [--provider all|claude|codex|agy|pi] [--dry-run] [--no-llm]
/global-memory on|off|list                Share or list global notes
/bg <text>         Send in background     /follow           Follow active run
/stop [id]         Stop active run        /steer [id] <msg> Steer active run
/busy reject|queue|steer                  Behavior for input while busy
/queue             List queued turns      /queue add <msg>  Queue next turn
/queue edit <req-id> <msg>                /queue cancel <req-id>
/queue now <req-id>                       /queue pause | /queue resume
/pr [list|watch|unwatch|status|check|link|create|comment|merge]
/pr watch [url] --fix [--owner <thread>] [--max-attempts 3]
/schedule [list|add|show|edit|pause|resume|run|delete]
/webhook [list|add|show|enable|disable|delete|deliveries|test]
/shell [--show|--remove|--clear]          Inspect or clear attached ! outputs
Start with // or \! to send a literal leading / or !
`

// reviseWindow is how long a sent message may be stopped to edit it again.
const reviseWindow = 10 * time.Second

func (c Client) repl(ctx context.Context, initial launch, in lineReader) error {
	if c.Err != nil {
		c.Err = &lockedWriter{w: c.Err}
	}
	selection := c.trackSelection()
	if c.OnREPL != nil {
		c.OnREPL(true)
		defer c.OnREPL(false)
	}
	st := c.style()
	steps := &stepTracker{}
	c.OnSteps = steps.set
	pg := newPersistentGuardian(!initial.noPersistent)
	pg.advisory = !initial.persistent
	pg.resolve = c.Resolve
	defer pg.close()
	var startedThread atomic.Value
	var allowMu sync.Mutex
	sessionAllows := map[string]bool{}
	pg.restricted = func() {
		allowMu.Lock()
		defer allowMu.Unlock()
		clear(sessionAllows)
	}
	var resumer *resumeReporter
	var resumeOrch atomic.Bool
	var resumeBase dialogue
	var resumeMu sync.Mutex
	events := host.Events{
		Started: func(thread, _ string) {
			if thread != "" {
				startedThread.Store(thread)
				resumeMu.Lock()
				snap := resumeBase
				snap.id = thread
				snap.scratch = false
				resumer.report(snap, resumeOrch.Load())
				resumeMu.Unlock()
			}
		},
		Input: func(ctx context.Context, q agent.Question) []string { return c.ask(ctx, in, q) },
		Confirm: func(ctx context.Context, a agent.Approval) agent.Decision {
			tid, _ := startedThread.Load().(string)
			allowMu.Lock()
			allowed := a.Action != "" && sessionAllows[tid+"\x00"+a.Action]
			allowMu.Unlock()
			// "Always" answers for the user, but never overrides a restriction.
			if !allowed || pg.decides() {
				dec, handled, mustAsk := c.evaluatePersistentApproval(ctx, pg, tid, a)
				if handled {
					return dec
				}
				allowed = allowed && !mustAsk
			}
			if allowed {
				if st.on {
					fmt.Fprintf(c.Err, "  %s %s\n", st.dim("✓"), st.dim("Auto-allowed "+field(a.Action)+" (session)"))
				}
				return agent.Decision{Allow: true}
			}
			dec, always := c.reviewWithSession(ctx, in, a)
			if always && dec.Allow && a.Action != "" {
				allowMu.Lock()
				sessionAllows[tid+"\x00"+a.Action] = true
				allowMu.Unlock()
			}
			return dec
		}}
	var resumedPrompts []string
	if initial.resume {
		opened, prompts, err := c.openSelectedWithPrompts(ctx, initial.selected)
		if err != nil {
			return err
		}
		initial.selected = opened
		resumedPrompts = prompts
		pg.recall(prompts)
	}
	d := newDialogue(initial)
	// A resumed thread keeps its stored mode even when --provider changes.
	stored := !initial.fork && hasExplicitPermission(initial.selected.Permission)
	if c.DefaultDangerousPermission && !d.access.plan && initial.permission == "" && !stored && policy.Bypass.Validate(d.provider) == nil && !c.permissionConfigured(d.dir) {
		d.access.dangerous = true
		d.access.next = policy.Bypass
	}
	defer func() {
		id := d.id
		if id == "" {
			if v, ok := startedThread.Load().(string); ok {
				id = v
			}
		}
		if id != "" && c.Out != nil {
			fmt.Fprintf(c.Out, "\n%s\n%s\n", st.dim("Resume this session with:"), st.cyan("hive --resume "+field(id)))
		}
	}()
	if !d.scratch && !d.skip {
		c.ensureDefaultAutoMemory(ctx, d.dir)
	}
	orchOn := initial.orch || (c.DefaultOrch && !initial.noOrch && !initial.explicitTarget)
	orch := newOrchestratorState(domain.DefaultTeam(), orchOn)
	autoCompact := newAutoCompactState(c.DefaultAutoCompact)
	resumer = newResumeReporter(c.Out, c.ANSI, c.ResumeToken, c.ResumePID, c.ResumeBin, c.currentTime)
	syncResume := func() {
		resumeOrch.Store(orch.enabled)
		resumeMu.Lock()
		resumer.noPersistent = !pg.enabled
		resumeBase = d
		resumer.report(d, orch.enabled)
		resumeMu.Unlock()
	}
	clearOnUserExit := func() {
		resumeMu.Lock()
		resumer.clear()
		resumeMu.Unlock()
		emitProgramStatus(c.Out, c.ANSI, statusClear, "", "", "", "", -1)
	}
	syncResume()
	if initial.prompt == "" {
		emitProgramStatus(c.Out, c.ANSI, statusIdle, "", "", "", "", -1)
	}
	if orchOn {
		orch.load(c.settings(false), d.dir)
	}
	bannerTarget := d.choice()
	if orchOn {
		bannerTarget = "✦ orch"
	}
	fmt.Fprint(c.Out, st.banner(initial.dir, bannerTarget, c.width()))
	if !d.fork && hasGoalState(initial.selected) {
		c.showGoal(pg, initial.selected)
	}
	if c.ReloadNotice {
		fmt.Fprintln(c.Err, st.green("↻ Reloaded updated hive binary"))
	}
	// The banner can omit or truncate the mode, and a first prompt may run
	// right away, so state it on its own line.
	if d.access.dangerous {
		fmt.Fprintln(c.Out, st.boldRed("DANGEROUS mode on (/dangerous off to disable)"))
	}
	c.showCheckHint(ctx, d)
	var checks checkLoop
	var info statusSummary
	var probe agyProbe
	defer probe.close()
	footerChanged := make(chan struct{}, 1)
	notifyQuota := func() {
		select {
		case footerChanged <- struct{}{}:
		default:
		}
	}
	startProbe := func() {
		if now := c.currentTime(); c.API != nil && c.AutoLimits != nil && probe.due(info, now) && c.AutoLimits(d.dir, "agy") {
			probe.start(ctx, c.API, info, now, notifyQuota)
		}
	}
	info.observeThread(initial.selected)
	stopActive := func() bool {
		if info.activeRun == "" || d.id == "" || c.API == nil {
			return false
		}
		stopCtx, stopCancel := context.WithTimeout(ctx, 3*time.Second)
		_, err := c.API.Call(stopCtx, host.Request{Op: host.Stop, Thread: d.id, Key: info.activeRun}, host.Events{})
		stopCancel()
		info.activeRun = ""
		info.canSteer = false
		if err == nil {
			fmt.Fprintln(c.Err, st.dim("Stopped active run."))
		}
		return true
	}
	side := newAsides()
	defer side.close()
	var drafts draftBox
	var queued []string
	var nextInitial string
	var held []string // queued behind a failed message that waits for an edit
	var early earlyStart
	var ed *lineinput.Editor
	if reader, ok := in.(*lineinput.Reader); ok && c.Raw != nil {
		var cachedDir string
		var cachedList []string
		filesFor := func(dir string) []string {
			if c.ListFiles == nil || dir == "" {
				return nil
			}
			if dir != cachedDir {
				cachedDir = dir
				cachedList = c.ListFiles(dir)
			}
			return cachedList
		}
		ed = &lineinput.Editor{
			Reader:        reader,
			Out:           c.Out,
			Raw:           c.Raw,
			Width:         c.Width,
			Resize:        c.Resize,
			IsFile:        c.IsFile,
			ANSI:          c.ANSI,
			Chrome:        true,
			ShellPrompt:   st.boldMagenta("! "),
			Placeholder:   "Ask anything (/ commands · @ files/agents · Ctrl+R history)",
			FooterChanged: footerChanged,
			Footer: func(w int) string {
				probe.collect(&info)
				startProbe()
				info.persistent, info.shell = pg.enabled, ed.TypingShell()
				info.stepsDone, info.stepsTotal, _ = activity.StepSummary(steps.snapshot())
				return c.composerFooter(d, info, orch, len(drafts.items), w)
			},
			Complete: func(prefix string) lineinput.Completion { return c.complete(d, prefix) },
			Popup: func(prefix string) lineinput.Popup {
				if info.activeRun == "" {
					early.typed(ctx, c, prefix, d, orch, submissionOptions{key: newID(), budget: initial.budget, mcp: initial.mcp, configured: c.Settings != nil})
				}
				return c.popup(d, prefix, filesFor)
			},
			OnBackTab: func() string {
				c.cycleMode(&d)
				return c.composerPrompt(d, info)
			},
			OnCtrlC: func(empty bool) bool {
				if stopActive() {
					return false
				}
				return empty
			},
		}
		if st.on {
			ed.Echo = st.userTurn
		}
		if selection != nil {
			ed.Raw = selection.enable
			ed.OnEvent = selection.handle
			c.late = &lateTranslations{changed: make(chan struct{}, 1)}
			defer c.late.stop()
			screen := c.Out.(*selectionWriter)
			ed.AboveChanged = c.late.changed
			ed.Above = func() func() { return c.late.above(screen) }
		}
		for _, p := range resumedPrompts {
			ed.AddHistory(p)
		}
	}
	var bgCompact *autoCompactJob
	if ed != nil {
		bgCompact = &autoCompactJob{}
		defer bgCompact.cancel()
	}
	limitsDirty := true
	side.cards = ed != nil && c.ANSI && c.HasInput != nil
	compose := func() Client {
		var limitsFn func(int) string
		if info.showLimits {
			snapshot := info
			snapshot.limits = maps.Clone(info.limits)
			limitsFn = func(width int) string {
				probe.collect(&snapshot)
				return formatLimitsRow(st, snapshot.limitSummaries(c.currentTime()), width)
			}
		}
		c.lookupBranch(d, &info)
		dSnap, infoSnap, orchSnap := d, info, orch
		contextFn := func(width int) string { return c.busyContextRow(dSnap, infoSnap, orchSnap, width) }
		return c.withComposerChrome(ed, contextFn, limitsFn)
	}
	var admitted atomic.Value
	var turnStarted time.Time
	var replaced bool // by a message typed during the turn
	beginTurn := func(opts busyQueueOptions) (Client, host.Events, busyQueueControl) {
		admitted.Store("")
		turnStarted, replaced = c.currentTime(), false
		turn := compose()
		turn.project = d.modelProject()
		base := events
		// Following a parent's run must not seed a pending fork.
		if !d.fork || opts.run == "" {
			base.Goal = func(notice, reason string, revision uint64) {
				turn.announceGoal(pg, goalNotice{notice, reason, revision})
			}
		}
		base.Started = func(thread, key string) {
			admitted.Store(thread)
			events.Started(thread, key)
		}
		opts.onSteered = pg.recordUserPrompt
		opts.thread = cmp.Or(opts.thread, d.id) // until the turn is accepted
		opts.asides, opts.budget = side, initial.budget
		// Keep one queue, so that a new message cannot overtake older ones.
		opts.pending, queued = queued, nil
		ev, ctrl := turn.startBusyQueueWithOptions(ctx, in, base, turn.announceQueued, opts)
		return turn, ev, ctrl
	}
	finishTurn := func(op host.Op, ctrl busyQueueControl, err error) bool {
		if ctrl.stop == nil {
			return false
		}
		limitsDirty = true
		queued = append(queued, ctrl.stop()...)
		if ed != nil && ctrl.steered != nil {
			for _, msg := range ctrl.steered() {
				ed.AddHistory(msg)
				replaced = true
			}
		}
		// A started turn is already saved, so continue its thread after any error.
		if thread := admitted.Load().(string); err != nil && op == host.Send && thread != "" {
			d.admitted(thread)
		}
		if errors.Is(err, errTurnInterrupted) {
			info.activeRun, info.canSteer = "", false
			if len(queued) > 0 {
				fmt.Fprintln(c.Err, st.cyan(fmt.Sprintf("↻ Stopped current turn — sending %d queued message(s)...", len(queued))))
			} else {
				fmt.Fprintln(c.Err, st.dim("Stopped."))
			}
			return true
		}
		if len(queued) > 0 {
			if err != nil && ed == nil {
				fmt.Fprintf(c.Err, "Not sent:\n%s\n", Safe(strings.Join(queued, "\n")))
				queued = nil
			} else if err != nil {
				nextInitial, held = nextQueued(queued)
				queued = nil
			} else {
				fmt.Fprintln(c.Err, st.cyan(fmt.Sprintf("↳ Sending %d queued message(s)...", len(queued))))
			}
		}
		return false
	}
	// A message stopped right away was probably sent by mistake.
	reviseStopped := func(text string, r host.Response, err error) {
		stopped := errors.Is(err, errTurnInterrupted) || err == nil && r.Outcome != nil && r.Outcome.Turn.Status == domain.Interrupted
		if stopped && ed != nil && !replaced && !ed.HasDraft() && len(queued) == 0 && nextInitial == "" && c.currentTime().Sub(turnStarted) <= reviseWindow {
			nextInitial = text
		}
	}
	var watchProject string
	defer func() {
		if c.modelWatch != nil {
			c.modelWatch.Close()
		}
	}()
	info.showLimits = ed != nil && c.API != nil
	var limitsLoadedAt time.Time
	syncLimits := func() {
		if ed == nil || c.API == nil {
			return
		}
		probe.collect(&info)
		now := c.currentTime()
		if !limitsDirty && !limitsLoadedAt.IsZero() && now.Sub(limitsLoadedAt) < limitsCacheTTL {
			return
		}
		limitCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		r, err := c.API.Call(limitCtx, host.Request{Op: host.Usage, CurrentProfiles: true}, host.Events{})
		cancel()
		if err == nil {
			info.observeUsage(r.Usage, true)
			startProbe()
		}
		limitsDirty = false
		limitsLoadedAt = now
	}
	beginLine := func() {
		if c.API != nil {
			if c.AutoModels && (c.modelWatch == nil || watchProject != d.modelProject()) {
				if c.modelWatch != nil {
					c.modelWatch.Close()
				}
				watchProject = d.modelProject()
				c.modelWatch = host.WatchModels(ctx, c.API, watchProject)
				if ed != nil {
					ed.PopupChanged = c.modelWatch.Changed()
				}
			}
			c.catalog = c.catalogsForLine(ctx, d)
		}
	}
	if initial.prompt != "" {
		beginLine()
		syncLimits()
		pg.recordUserPrompt(initial.prompt)
		q := initial.request()
		pg.prepare(&q)
		before := c.beforeCheck(ctx, d, q, false)
		turn, turnEvents, queueCtrl := beginTurn(busyQueueOptions{planMode: d.access.plan, dangerous: d.access.dangerous, allowSteer: d.busy != "queue"})
		var v host.Response
		var err error
		if orch.enabled {
			routedRole, orchTargets, orchGuide := turn.routeOrchestrated(ctx, &d, &orch, initial.prompt)
			if orchTargets != "" && q.Op == host.Send {
				q.Submit.Delegate = true
				q.Submit.AutoDelegate = true
				q.Submit.DelegateTargets = orchTargets
				q.Submit.TeamGuide = orchGuide
			}
			if routedRole.ID != "" && q.Op == host.Send {
				v, err = turn.sendWithFallback(ctx, &d, &orch, routedRole, q, submissionOptions{key: newID(), budget: initial.budget, mcp: initial.mcp, configured: c.Settings != nil}, &turnEvents)
			} else {
				if q.Op == host.Send {
					d.access.apply(&q.Submit)
				}
				v, err = turn.call(ctx, q, false, &turnEvents)
			}
		} else {
			if q.Op == host.Send {
				d.access.apply(&q.Submit)
			}
			v, err = turn.call(ctx, q, false, &turnEvents)
		}
		queueCtrl.stopSteer()
		c.afterCheck(ctx, turn, &checks, before, v, err)
		interrupted := finishTurn(host.Send, queueCtrl, err)
		// In the input box, these would run a command instead.
		if strings.IndexAny(initial.prompt, `/!\`) != 0 {
			reviseStopped(initial.prompt, v, err)
		}
		if err == nil {
			d.applied(host.Send, v)
			if v.Outcome != nil {
				info.observeTurn(v.Outcome.Turn)
				c.maybeAutoCompactAsync(ctx, d, &orch, &autoCompact, v.Outcome.Turn, bgCompact)
			}
			if ed != nil && !strings.HasPrefix(initial.prompt, "!") {
				ed.AddHistory(initial.prompt)
			}
		} else if !interrupted {
			if turn.composer() == nil || ctx.Err() != nil {
				return err
			}
			fmt.Fprintln(c.Err, st.errorLine(err.Error()))
		}
	}
	for ctx.Err() == nil {
		side.leave(d.id)
		if len(queued) == 0 && checks.repair == "" {
			if side.isOpen() {
				queued = compose().viewAside(ctx, in, side)
			}
			if len(queued) == 0 {
				c.finishAsides(ctx, side)
			}
		}
		if c.ReloadIfUpdated != nil && bufferedBytes(in) == 0 && !bgCompact.pending() && c.late.empty() && len(queued) == 0 && nextInitial == "" && checks.attempts == 0 &&
			info.activeRun == "" && d.shells.Empty() && d.files.Empty() && !d.scratch && !d.worktree && !d.fork && !(d.id == "" && (pg.goal != "" || pg.goalCleared)) {
			state := ReloadState{
				Dir:          d.dir,
				ThreadID:     d.id,
				Provider:     d.provider,
				Model:        d.model,
				Effort:       d.effortOverride,
				Orch:         orch.enabled,
				NoPersistent: !pg.enabled,
				Dangerous:    d.access.dangerous,
				Plan:         d.access.plan,
				Permission:   d.access.current(),
			}
			if err := c.ReloadIfUpdated(state); err != nil {
				fmt.Fprintln(c.Err, st.yellow("Updated binary detected; auto-reload failed: "+Safe(err.Error())))
			}
		}
		beginLine()
		syncLimits()
		syncResume()
		if ed != nil && d.id != "" && (info.activeRun != "" || info.waiting > 0) {
			if stRes, err := c.checkedStatus(ctx, d.id); err == nil {
				info.observeStatus(stRes)
				t := stRes.Thread
				if !d.fork && (t.GoalProposal != "" && pg.shownGoal != proposal(t) || t.GoalAuto && t.Goal != pg.goal) {
					c.showGoal(pg, t)
				}
			}
		}
		if info.activeRun != "" {
			setWindowTitle(c.Out, c.ANSI, "running", d.label())
			emitProgramStatus(c.Out, c.ANSI, statusWorking, "", "", "", "Background run active", -1)
		} else {
			setWindowTitle(c.Out, c.ANSI, "idle", d.label())
		}
		var line string
		var err error
		isRepair, ranShell := false, false
		var shellSource shellInput
		fromQueue := len(queued) > 0
		if fromQueue {
			checks.stopRepair()
			line, queued = nextQueued(queued)
			if st.on {
				fmt.Fprint(c.Out, st.userTurn(line))
			}
		} else if prompt, label, attempt, ok := checks.takeRepair(); ok {
			line = prompt
			isRepair = true
			fmt.Fprintln(c.Out, st.dim(fmt.Sprintf("↻ Repairing %s (%d/%d)...", field(label), attempt, check.MaxRepairs)))
		} else if ed != nil {
			hadPrefill := nextInitial != ""
			early = earlyStart{}
			c.lookupBranch(d, &info)
			line, err = ed.EditWithInitial(ctx, c.composerPrompt(d, info), nextInitial)
			nextInitial = ""
			queued, held = held, nil
			if !hadPrefill {
				if !ed.LastPasted() {
					shellSource = shellTyped
				} else if ed.TypedPrefixBeforePaste() {
					shellSource = shellConfirmPaste
				}
			}
		} else {
			shellSource = shellTyped
			fmt.Fprint(c.Out, st.prompt(d.label(), d.choice()))
			if c.Interrupts != nil {
				readCtx, cancelRead := context.WithCancel(ctx)
				readDone := make(chan struct{})
				watchDone := make(chan struct{})
				var interruptedIdle atomic.Bool
				go func() {
					defer close(watchDone)
					select {
					case <-readDone:
					case <-ctx.Done():
					case <-c.Interrupts:
						interruptedIdle.Store(true)
						cancelRead()
					}
				}()
				line, err = in.ReadLine(readCtx)
				close(readDone)
				<-watchDone
				cancelRead()
				if interruptedIdle.Load() {
					if stopActive() {
						continue
					}
					clearOnUserExit()
					return nil
				}
			} else {
				line, err = in.ReadLine(ctx)
			}
		}
		if errors.Is(err, io.EOF) {
			if ctx.Err() == nil {
				clearOnUserExit()
			}
			return nil
		}
		if err != nil {
			return err
		}
		if strings.TrimSpace(line) == "" {
			continue
		}
		if usesConversation(line) {
			bgCompact.join(ctx, c)
			if ctx.Err() != nil {
				return ctx.Err()
			}
		}
		if strings.HasPrefix(line, "!") {
			ran, message := c.handleShellBang(ctx, &d, in, line, shellSource)
			if ran && shellSource == shellTyped && ed != nil && !shell.HasSensitive(strings.TrimPrefix(line, "!")) {
				ed.AddHistory(line)
			}
			if message == "" {
				continue
			}
			line, ranShell = message, true
			bgCompact.join(ctx, c)
			if ctx.Err() != nil {
				return ctx.Err()
			}
		}
		if !isRepair {
			checks.attempts = 0
			if ed != nil && !ranShell {
				ed.AddHistory(line)
			}
		}
		typed := line
		var q host.Request
		cmd, arg := split(line)
		if arg != "" && noArguments(cmd, arg) {
			fmt.Fprintln(c.Err, cmd, "takes no arguments")
			continue
		}
		switch cmd {
		case "/quit", "/exit":
			clearOnUserExit()
			return nil
		case "/help":
			fmt.Fprint(c.Out, commands)
			if c.supportsPlan(d.provider) {
				fmt.Fprintln(c.Out, "/plan [text]         Request a plan (/permissions default to resume work)")
			}
			if arg == "all" {
				fmt.Fprint(c.Out, moreCommands)
			}
			continue
		case "/clear":
			d.clear(initial.skip)
			startedThread.Store("")
			info.resetThread()
			steps.clear()
			pg.reset("")
			if c.late != nil {
				c.late.stop()
			}
			clearScreen(c.Out, c.ANSI)
			emitProgramStatus(c.Out, c.ANSI, statusIdle, "", "", "", "", -1)
			continue
		case "/new", "/worktree", "/scratch":
			if cmd != "/worktree" && arg != "" && !knownProvider(arg) {
				fmt.Fprintln(c.Err, cmd, "[codex|claude|agy|pi]")
				continue
			}
			var cfg domain.Settings
			if cmd != "/scratch" {
				cfg = c.settings(true)
			}
			d.start(cmd, arg, initial.skip, cfg)
			startedThread.Store("")
			info.resetThread()
			steps.clear()
			pg.reset("")
			emitProgramStatus(c.Out, c.ANSI, statusIdle, "", "", "", "", -1)
			continue
		case "/threads":
			q.Op = host.List
			q.Query.State = arg
		case "/search":
			if arg == "" {
				fmt.Fprintln(c.Err, "/search <query>")
				continue
			}
			q.Op, q.Query.Text = host.List, arg
		case "/rename", "/retitle", "/pin", "/unpin", "/settle", "/snooze", "/archive", "/restore", "/undo-state":
			needsValue := cmd == "/rename" || cmd == "/snooze"
			if d.id == "" || needsValue != (arg != "") {
				fmt.Fprintln(c.Err, "Open a thread and check arguments (see /help)")
				continue
			}
			q.Op, q.Thread = host.Organize, d.id
			q.Edit = usecase.ThreadChange{Action: cmd[1:], Value: arg}
		case "/resume":
			t, prompts, e := c.resumeDialogueWithPrompts(ctx, d.dir, arg, in)
			if e != nil {
				fmt.Fprintln(c.Err, st.errorLine(e.Error()))
				continue
			}
			if t.ID == "" {
				continue
			}
			d.resume(t, initial.skip)
			steps.clear()
			pg.reset(t.Goal)
			pg.recall(prompts)
			if hasGoalState(t) {
				c.showGoal(pg, t)
			}
			if d.access.dangerous && c.permissionConfigured(d.dir) {
				d.access.dangerous = false
				d.access.next = ""
			}
			if !d.scratch && !d.skip {
				c.ensureDefaultAutoMemory(ctx, d.dir)
			}
			info.resetThread()
			info.observeThread(t)
			limitsDirty = true
			if ed != nil {
				for _, p := range prompts {
					ed.AddHistory(p)
				}
			}
			emitProgramStatus(c.Out, c.ANSI, statusIdle, "", "", "", "", -1)
			continue
		case "/draft":
			restored, err := c.handleDraft(&d, &drafts, arg, ed != nil)
			if err != nil {
				fmt.Fprintln(c.Err, st.errorLine(err.Error()))
				continue
			}
			if restored != "" {
				nextInitial = restored
			}
			continue
		case "/mention":
			if err := c.mention(ctx, &d, arg); err != nil {
				fmt.Fprintln(c.Err, st.errorLine(ErrorText(err)))
			}
			continue
		case "/shell":
			if err := c.handleShellSlash(&d, arg); err != nil {
				fmt.Fprintln(c.Err, st.errorLine(err.Error()))
			}
			continue
		case "/permissions":
			if arg == "" {
				c.pickPermission(ctx, d.provider, &d.access, in)
			} else {
				c.permissions(d.provider, &d.access, arg)
			}
			continue
		case "/auto":
			c.enableAuto(d.provider, &d.access, arg)
			continue
		case "/dangerous":
			c.toggleDangerous(d.provider, &d.access, arg)
			continue
		case "/model":
			next := d
			if orch.enabled {
				next.effort = next.effortOverride
			}
			selected, err := c.chooseModel(ctx, &next, arg, in)
			if err != nil {
				return err
			}
			if selected {
				d = next
			}
			if orch.enabled && selected {
				orch.enabled = false
				fmt.Fprintln(c.Err, st.dim("Pinned model; orchestration paused (/orch on to resume)"))
			}
			continue
		case "/effort":
			c.handleEffort(&d, arg, ctx, in)
			continue
		case "/orch":
			c.handleOrch(&orch, &d, arg)
			continue
		case "/steps":
			c.handleSteps(steps)
			continue
		case "/goal":
			if sub, _ := split(arg); fromQueue && (sub == "accept" || sub == "reject") {
				fmt.Fprintln(c.Err, "Review /goal and decide while idle.")
				continue
			}
			c.handleGoal(ctx, d, pg, steps, arg)
			continue
		case "/persistent":
			c.handlePersistent(pg, arg)
			continue
		case "/thinking":
			c.handleThinking(arg)
			continue
		case "/language":
			c.handleLanguage(ctx, d.modelProject(), arg)
			continue
		case "/team":
			c.handleTeam(ctx, &orch, &d, arg)
			continue
		case "/compact":
			c.handleCompactCommand(ctx, d, &orch, &autoCompact, arg)
			continue
		case "/check":
			c.handleCheck(ctx, d, &checks, arg)
			continue
		case "/diff", "/git", "/context", "/fork", "/rewind", "/history", "/stop", "/follow":
			if cmd == "/follow" {
				if d.id == "" {
					fmt.Fprintln(c.Err, "Open a thread first")
					continue
				}
				run := arg
				if run == "" {
					stRes, e := c.checkedStatus(ctx, d.id)
					if e != nil || stRes.Thread.Active == "" {
						fmt.Fprintln(c.Err, "No active run to follow")
						continue
					}
					run = stRes.Thread.Active
				}
				q = host.Request{Op: host.Follow, Thread: d.id, Key: run}
				break
			}
			if cmd == "/stop" && arg == "" && d.id != "" {
				stRes, e := c.checkedStatus(ctx, d.id)
				if e != nil {
					fmt.Fprintln(c.Err, st.errorLine(e.Error()))
					continue
				}
				if arg = stRes.Thread.Active; arg == "" {
					fmt.Fprintln(c.Err, "No active run to stop")
					continue
				}
			}
			q, err = d.threadCommand(cmd, arg)
			if err != nil {
				fmt.Fprintln(c.Err, err)
				continue
			}
			if cmd == "/fork" {
				steps.clear()
				pg.reset("")
				side.leave("")
			}
			if q.Op == "" {
				continue
			}
		case "/status":
			label := d.dir
			if d.scratch {
				label = "scratch (unassigned)"
			}
			fmt.Fprintf(c.Out, "Next target  %s  Workspace  %s\n", field(d.choice()), field(label))
			c.settingsStatus(d.dir, d.provider, initial.budget, d.scratch)
			if d.id == "" {
				q.Op = host.Usage
			} else {
				q.Op, q.Thread = host.Status, d.id
			}
		case "/busy":
			switch arg {
			case "reject", "queue", "steer":
				d.busy = arg
			default:
				fmt.Fprintln(c.Err, "/busy reject|queue|steer")
			}
			continue
		case "/btw":
			fmt.Fprint(c.Err, c.askAside(ctx, side, usecase.Submit{Thread: d.id, Text: arg, Provider: d.provider, Model: d.model, HistoryBudget: initial.budget}))
			continue
		case "/steer", "/queue":
			if cmd == "/steer" {
				if arg != "" && d.id != "" {
					if _, body := split(arg); (body == "" || strings.HasPrefix(arg, "[#Image")) && info.activeRun != "" {
						arg = info.activeRun + " " + arg
					}
				}
				q, err = steerCommand(d.id, arg)
			} else {
				q, err = queueCommand(d.id, arg)
			}
			if err != nil {
				fmt.Fprintln(c.Err, err)
				continue
			}
			pg.recordUserPrompt(q.Submit.Text)
		case "/usage":
			q, _, err = usageRequest(strings.Fields(arg), d.id, true, d.provider)
			if err != nil {
				fmt.Fprintln(c.Err, "/usage [--all] [--since 24h|7d|30d|90d|all] [--group-by project|session] [--model NAME]  /usage --refresh [--provider NAME | --all]")
				continue
			}
		case "/schedule", "/pr", "/webhook":
			if c.Manage == nil {
				fmt.Fprintf(c.Err, "%s is unavailable in this session\n", cmd)
				continue
			}
			parsedArgs := splitCommandArgs(arg)
			if len(parsedArgs) == 0 {
				parsedArgs = []string{"list"}
			}
			if err := c.Manage(ctx, strings.TrimPrefix(cmd, "/"), parsedArgs, d.id, c.API, c.Out); err != nil {
				fmt.Fprintln(c.Err, Safe(err.Error()))
			}
			continue
		case "/mcp":
			c.handleMCP(ctx, d, arg, in)
			continue
		case "/skills":
			if c.Manage == nil {
				fmt.Fprintln(c.Err, "/skills is unavailable in this session")
				continue
			}
			parsedArgs := splitCommandArgs(arg)
			if len(parsedArgs) == 0 {
				parsedArgs = []string{"list"}
			}
			hasProject := false
			for _, a := range parsedArgs {
				if a == "--project" || strings.HasPrefix(a, "--project=") {
					hasProject = true
					break
				}
			}
			if !hasProject && d.dir != "" {
				parsedArgs = append(parsedArgs, "--project", d.dir)
			}
			if err := c.Manage(ctx, "skills", parsedArgs, d.id, c.API, c.Out); err != nil {
				fmt.Fprintln(c.Err, Safe(err.Error()))
			}
			continue
		case "/memory", "/global-memory":
			scope, enabled := d.dir, &d.share
			if cmd == "/global-memory" {
				scope, enabled = domain.GlobalMemory, &d.global
			}
			if arg == "on" || arg == "off" {
				*enabled = arg == "on"
				if cmd == "/memory" {
					d.skip = arg == "off"
				}
				continue
			}
			if d.scratch && cmd == "/memory" {
				fmt.Fprintln(c.Err, "Project memory is unavailable until the scratch workspace is assigned (send a turn first)")
				continue
			}
			if cmd == "/memory" {
				if sub, rest := split(arg); sub == "import" {
					if c.Manage == nil {
						fmt.Fprintln(c.Err, "/memory import is unavailable in this session")
						continue
					}
					parsedArgs := splitCommandArgs(rest)
					hasProject := false
					for _, a := range parsedArgs {
						if a == "--project" || strings.HasPrefix(a, "--project=") {
							hasProject = true
							break
						}
					}
					if !hasProject && d.dir != "" {
						parsedArgs = append([]string{"--project", d.dir}, parsedArgs...)
					}
					if err := c.Manage(ctx, "memory-import", parsedArgs, d.id, c.API, c.Out); err != nil {
						fmt.Fprintln(c.Err, Safe(err.Error()))
					}
					continue
				}
			}
			q, err = noteCommand(scope, arg)
			if err != nil {
				fmt.Fprintln(c.Err, err)
				continue
			}
		default:
			switch {
			case cmd == "/plan":
				if !c.supportsPlan(d.provider) {
					if !d.access.dangerous && d.access.next == policy.Bypass {
						d.access.next = policy.Default
					}
					fmt.Fprintln(c.Err, usecase.ErrPlanUnavailable)
					continue
				}
				d.access = permissionChoice{plan: true}
				fmt.Fprintln(c.Out, "Switched to plan mode. Use /permissions default to resume normal work.")
				if arg == "" {
					continue
				}
				line = arg
			case cmd == "/skill":
				name, rest := split(arg)
				name = strings.TrimPrefix(strings.TrimSpace(name), "$")
				if name == "" {
					fmt.Fprintln(c.Err, "/skill <name> [prompt]")
					continue
				}
				if rest == "" {
					line = "Use $" + name
				} else {
					line = "$" + name + " " + rest
				}
			case cmd == "/bg":
				if arg == "" {
					fmt.Fprintln(c.Err, "/bg <text>")
					continue
				}
				q.Detach = true
				line = arg
			case strings.HasPrefix(line, "//"):
				line = line[1:]
			case strings.HasPrefix(line, `\!`):
				line = line[1:]
			case isCommand(line):
				fmt.Fprintln(c.Err, "Unknown command (see /help)")
				continue
			}
			if !isRepair && !ranShell {
				pg.recordUserPrompt(line)
			}
			var orchTargets, orchGuide string
			var routedRole domain.RoleSpec
			var routed bool
			if orch.enabled && !q.Detach {
				intent := line
				if isRepair {
					// Check output is untrusted and must not pick the model.
					intent = "Fix the failing check"
				} else if ranShell {
					intent = "Continue with the result" // a command names no role
				}
				routedRole, orchTargets, orchGuide = c.routeOrchestrated(ctx, &d, &orch, intent)
				routed = routedRole.ID != ""
			}
			target := d
			if isRepair {
				// Never steer or queue a repair behind someone else's run.
				target.busy = "reject"
			}
			q, err = c.routeMessage(ctx, target, line, q.Detach)
			if err != nil {
				if isRepair {
					checks.stopRepair()
				}
				fmt.Fprintln(c.Err, st.errorLine(err.Error()))
				continue
			}
			q.Submit.SkipAutoGoal = isRepair || ranShell
			q.Submit.RanShell = ranShell
			if orchTargets != "" && q.Op == host.Send {
				q.Submit.Delegate = true
				q.Submit.AutoDelegate = true
				q.Submit.DelegateTargets = orchTargets
				q.Submit.TeamGuide = orchGuide
			}
			if routed && q.Op == host.Send {
				pg.prepare(&q)
				before := c.beforeCheck(ctx, d, q, isRepair)
				turn, turnEvents, queueCtrl := beginTurn(busyQueueOptions{planMode: d.access.plan, dangerous: d.access.dangerous, allowSteer: d.busy != "queue"})
				r, err := turn.sendWithFallback(ctx, &d, &orch, routedRole, q, submissionOptions{key: newID(), directFork: cmd == "/fork", skipShell: isRepair, budget: initial.budget, mcp: initial.mcp, configured: c.Settings != nil}, &turnEvents)
				queueCtrl.stopSteer()
				c.afterCheck(ctx, turn, &checks, before, r, err)
				interrupted := finishTurn(q.Op, queueCtrl, err)
				if !isRepair && !ranShell { // the command would run again
					reviseStopped(typed, r, err)
				}
				if interrupted {
					continue
				}
				if err != nil {
					fmt.Fprintln(c.Err, st.errorLine(err.Error()))
					continue
				}
				d.applied(q.Op, r)
				if r.Outcome != nil {
					info.observeTurn(r.Outcome.Turn)
					c.maybeAutoCompactAsync(ctx, d, &orch, &autoCompact, r.Outcome.Turn, bgCompact)
				}
				continue
			}
		}
		if q.Op == host.Steer && d.access.plan {
			if err := c.checkPlanSteer(ctx, q); err != nil {
				fmt.Fprintln(c.Err, err)
				continue
			}
		}
		pg.prepare(&q)
		switch q.Op {
		case host.Send, host.Enqueue, host.Steer:
			if err := d.prepareSubmission(&q, submissionOptions{key: newID(), directFork: cmd == "/fork", skipShell: isRepair, budget: initial.budget, mcp: initial.mcp, configured: c.Settings != nil}); err != nil {
				if isRepair {
					checks.stopRepair()
				}
				fmt.Fprintln(c.Err, err)
				continue
			}
		}
		var before checkBefore
		turn, turnEvents := c, events
		var queueCtrl busyQueueControl
		if q.Op == host.Send && !q.Detach || q.Op == host.Follow {
			opts := busyQueueOptions{planMode: d.access.plan, dangerous: d.access.dangerous, allowSteer: d.busy != "queue"}
			if q.Op == host.Send && !q.Detach {
				before = c.beforeCheck(ctx, d, q, isRepair)
			} else {
				opts.thread, opts.run = q.Thread, q.Key
				opts.allowSteer = opts.allowSteer && d.files.Empty() && d.shells.Empty() && !(!d.access.dangerous && d.access.next == policy.Bypass)
			}
			turn, turnEvents, queueCtrl = beginTurn(opts)
		}
		r, err := turn.call(ctx, q, false, &turnEvents)
		if queueCtrl.stopSteer != nil {
			queueCtrl.stopSteer()
		}
		if q.Op == host.Send && !q.Detach {
			c.afterCheck(ctx, turn, &checks, before, r, err)
		}
		interrupted := finishTurn(q.Op, queueCtrl, err)
		// Another /fork would branch off the thread of the first one.
		if q.Op == host.Send && !q.Detach && !isRepair && !ranShell && cmd != "/fork" {
			reviseStopped(typed, r, err)
		}
		if interrupted {
			continue
		}
		if err != nil {
			fmt.Fprintln(c.Err, st.errorLine(err.Error()))
			continue
		}
		d.applied(q.Op, r)
		if q.Op == host.Rewind {
			steps.clear()
			pg.reset("")
		}
		if q.Op == host.Usage && r.Report == nil {
			if q.Refresh || q.Provider != "" || q.CurrentProfiles {
				info.observeUsage(r.Usage, q.Provider == "")
				limitsDirty = false
				limitsLoadedAt = c.currentTime()
			} else {
				limitsDirty = true
			}
		}
		if cmd == "/usage" && isLatestUsage(q) {
			c.showTotals(ctx, q.Thread)
		}
		if r.Accepted != nil {
			info.activeRun = r.Accepted.Key
		}
		if r.Enqueued != nil && r.Enqueued.Waiting {
			info.waiting++
		}
		if r.Outcome != nil {
			info.observeTurn(r.Outcome.Turn)
			if q.Op == host.Send && !q.Detach {
				c.maybeAutoCompactAsync(ctx, d, &orch, &autoCompact, r.Outcome.Turn, bgCompact)
			}
		}
		if r.Status != nil {
			info.observeStatus(r.Status)
			if t := r.Status.Thread; !d.fork && hasGoalState(t) {
				c.showGoal(pg, t)
			}
		}
		if q.Op == host.Stop {
			info.activeRun = ""
			info.canSteer = false
		}
		if q.Op == host.Status {
			limitsDirty = true
			if _, e := c.call(ctx, host.Request{Op: host.Usage, Thread: d.id}, false, nil); e != nil {
				fmt.Fprintln(c.Err, st.errorLine(e.Error()))
			}
		}
		if r.Accepted != nil && d.scratch {
			if v, err := c.API.Call(ctx, host.Request{Op: host.Status, Thread: d.id}, host.Events{}); err == nil {
				d.observeWorkspace(v.Status)
			}
		}
	}
	return ctx.Err()
}
