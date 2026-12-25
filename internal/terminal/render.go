package terminal

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

var errTurnInterrupted = errors.New("interrupted")

func drainInterrupts(ch <-chan struct{}) {
	if ch == nil {
		return
	}
	for {
		select {
		case <-ch:
		default:
			return
		}
	}
}

// Safe avoids terminal control sequences, including a split OSC or CSI.
func Safe(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= ' ' && r < 0x7f || r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return '�'
		}
		return r
	}, s)
}
func field(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(Safe(s), "\t", "\\t"), "\n", "\\n")
}

// consumeLines sends complete lines straight to the renderer. For a partial
// line, append only the new bytes rather than reparsing the whole prefix on
// each token. UTF-8 and CRLF can both straddle chunks.
func consumeLines(buf *strings.Builder, chunk string, emit func(string)) {
	for {
		line, rest, ok := strings.Cut(chunk, "\n")
		if !ok {
			buf.WriteString(chunk)
			return
		}
		if buf.Len() != 0 {
			buf.WriteString(line)
			line = buf.String()
			buf.Reset()
		}
		emit(strings.TrimSuffix(line, "\r"))
		chunk = rest
	}
}

func (c Client) call(ctx context.Context, q host.Request, machine bool, interactive *host.Events) (host.Response, error) {
	var h host.Events
	var streamed strings.Builder
	var announced goalNotice
	var progress bool
	var needDivider bool
	var spin *spinner
	var thoughts *thoughtPrinter
	var md *markdownStream
	var workers *workerTracker
	// Finished translations show up beside the events, which are serial.
	var screen sync.Mutex
	var translations *translator
	var beside []passage  // translations that cannot replace their original
	var retry *time.Timer // while they cannot do so yet
	var streaming, ended bool
	var heldGoals []func()
	turnStarted := c.currentTime()
	// The call whose line is the latest output, so its result can hang under it.
	var last int
	panel := c.composer()
	flushText := func() {
		md.Flush()
		panel.setUnfinished("")
	}
	showBeside := func(agent, label, text string) {
		p := newThoughtPrinter(c.Err, c.style(), agent, c.width, true)
		p.label, p.below = label, true
		p.write(text, nil)
		p.flush(nil)
		thoughts.resetBlock()
		needDivider, last = true, 0
	}
	showProblem := func() {
		if err := translations.problem(); err != nil {
			showBeside("", "Translation stopped", err.Error())
		}
	}
	var showTranslations func(wait bool)
	showTranslations = func(wait bool) {
		if ended || translations == nil {
			return
		}
		if wait && panel.waiting() {
			if retry == nil {
				retry = time.AfterFunc(translationRetry, func() {
					screen.Lock()
					defer screen.Unlock()
					retry = nil
					showTranslations(true)
				})
			}
			return
		}
		for _, p := range translations.take() {
			if !panel.replace(p) {
				beside = append(beside, p)
			}
		}
		if streaming {
			return
		}
		spin.pause()
		for _, p := range beside {
			showBeside(p.agent, "thinking ("+translations.lang.Name+")", p.text)
		}
		beside = nil
		showProblem()
		spin.resume("")
	}
	showGoals := func() {
		for _, show := range heldGoals {
			show()
		}
		heldGoals = nil
	}
	show := func(rows, sgr string, render func(string) string) *original {
		if w, ok := c.Err.(*busyOutput); ok && translations != nil {
			return w.show(rows, sgr, render)
		}
		_, _ = io.WriteString(c.Err, rows)
		return nil
	}
	// settle ends a piece of the reply. Notices and translations printed below
	// it wait, so that they never split a paragraph, a table or a code block.
	settle := func() {
		if streaming {
			if c.style().on {
				flushText()
			}
			streaming = false
			thoughts.resetBlock()
		}
		showGoals()
		showTranslations(true)
	}
	emitDivider := func() {
		if !needDivider || !c.style().on {
			return
		}
		needDivider = false
		fmt.Fprintf(c.Out, "\n%s\n\n", c.style().dim(strings.Repeat("─", c.width())))
	}
	titleLabel := q.Thread
	if titleLabel == "" {
		titleLabel = q.Submit.Thread
	}
	var runMu sync.Mutex
	runThread, runKey := q.Thread, q.Key
	if q.Op == host.Send {
		runThread, runKey = q.Submit.ThreadID(), q.Submit.Key
	}
	var statusMu sync.Mutex
	stepsProgress := -1
	var lastRootStatus string
	lastWorkerStatus := map[int]string{}
	emitRootStatus := func(state, kind, msg string, progress int) {
		if !c.ANSI || c.Err == nil {
			return
		}
		seq := formatProgramStatus(state, "", kind, "", msg, progress)
		if seq == "" {
			return
		}
		statusMu.Lock()
		if lastRootStatus == seq {
			statusMu.Unlock()
			return
		}
		lastRootStatus = seq
		statusMu.Unlock()
		_, _ = io.WriteString(c.Err, seq)
	}
	if !machine {
		st := c.style()
		md = newMarkdownStream(c.Out, st, c.Width)
		waiting := q.Op == host.Send && !q.Detach || q.Op == host.Follow
		if waiting {
			setWindowTitle(c.Err, c.ANSI, "running", titleLabel)
			emitRootStatus(statusWorking, "", "Working", -1)
			spin = startSpinnerWithWidth(c.Err, st, c.ANSI, "", 0, c.Width)
			defer spin.stop()
		}
		if interactive != nil {
			if interactive.Goal != nil && waiting {
				announce := func(notice, reason string, revision uint64) {
					spin.pause()
					if streamed.Len() != 0 {
						flushText()
					}
					interactive.Goal(notice, reason, revision)
					announced = goalNotice{notice, reason, revision}
					spin.resume("")
				}
				h.Goal = func(notice, reason string, revision uint64) {
					if streaming && !ended {
						heldGoals = append(heldGoals, func() { announce(notice, reason, revision) })
						return
					}
					announce(notice, reason, revision)
				}
			}
			if interactive.Confirm != nil {
				h.Confirm = func(ctx context.Context, a agent.Approval) agent.Decision {
					if thoughts.flush(spin.pause) {
						needDivider = true
					}
					spin.pause()
					last = 0
					setWindowTitle(c.Err, c.ANSI, "approval", titleLabel)
					approvalMsg := "Approval required"
					if a.Action != "" {
						approvalMsg = "Approve " + a.Action
					}
					statusMu.Lock()
					prog := stepsProgress
					statusMu.Unlock()
					emitRootStatus(statusBlocked, blockKindPermission, approvalMsg, prog)
					notifyTerminal(c.Err, c.ANSI && c.Interactive && !c.NoColor, "hive: approval required")
					d := interactive.Confirm(ctx, a)
					setWindowTitle(c.Err, c.ANSI, "running", titleLabel)
					emitRootStatus(statusWorking, "", "Working", prog)
					spin.resume("Working")
					return d
				}
			}
			if interactive.Input != nil {
				h.Input = func(ctx context.Context, q agent.Question) []string {
					if thoughts.flush(spin.pause) {
						needDivider = true
					}
					spin.pause()
					last = 0
					setWindowTitle(c.Err, c.ANSI, "input", titleLabel)
					inputMsg := "Input required"
					if q.Text != "" {
						inputMsg = q.Text
					} else if q.Header != "" {
						inputMsg = q.Header
					}
					statusMu.Lock()
					prog := stepsProgress
					statusMu.Unlock()
					emitRootStatus(statusBlocked, blockKindQuestion, inputMsg, prog)
					notifyTerminal(c.Err, c.ANSI && c.Interactive && !c.NoColor, "hive: input required")
					ans := interactive.Input(ctx, q)
					setWindowTitle(c.Err, c.ANSI, "running", titleLabel)
					emitRootStatus(statusWorking, "", "Working", prog)
					spin.resume("Working")
					return ans
				}
			}
			if q.Op == host.Send && !q.Submit.Plan && !q.Detach && !q.Submit.RanShell && agent.Targets(q.Submit.Text) != "" {
				q.Submit.Delegate = true
			}
		}
		h.Started = func(thread, key string) {
			runMu.Lock()
			runThread, runKey = thread, key
			runMu.Unlock()
			if interactive != nil && interactive.Started != nil {
				interactive.Started(thread, key)
			}
			spin.pause()
			// A styled terminal shows the spinner instead; IDs stay in /status.
			if !st.on {
				fmt.Fprintf(c.Err, "%s %s  %s\n", st.dim("["+field(thread)+"]"), st.cyan("started"), st.dim("request="+field(key)))
			}
			spin.resume("Thinking")
		}
		if mode := c.activityMode(); mode != "none" && mode != "final" {
			// A styled interactive terminal shows each call's primary argument,
			// so parallel calls stay distinguishable; raw output stays verbose-only.
			h.Details = (c.Verbose || c.Interactive && st.on) && q.Op == host.Send && !q.Detach
			// Top-level calls come from the turn's own target; delegated
			// calls already name their child agent.
			runner := q.Submit.Provider
			if q.Submit.Model != "" {
				runner += "/" + q.Submit.Model
			}
			thoughts = newThoughtPrinter(c.Err, st, runner, c.width, !c.HideThinking)
			if st.on && !c.HideThinking {
				// Without the project, its own setting for this is unknown. A new
				// scratch project has none.
				project := cmp.Or(c.project, q.Submit.Project)
				if lang, ok := c.settings(false).Language(project); ok && (project != "" || q.Submit.Scratch) && q.Op == host.Send {
					translations = newTranslator(ctx, lang, c.translate(q.Submit.ThreadID(), project, lang), func() {
						screen.Lock()
						defer screen.Unlock()
						if ended {
							c.late.signal()
						}
						showTranslations(true)
					})
					thoughts.show = show
					thoughts.printed = func(line string, paragraph bool, at *original) {
						translations.add(0, passage{thoughts.agent, line, paragraph, at, at})
					}
				}
				h.Thinking = func(delta string) {
					settle()
					if thoughts.write(delta, spin.pause) {
						needDivider = true
						last = 0
					}
					spin.addThought(delta)
				}
				h.Narration = func(text string) {
					settle()
					if thoughts.narrate(text, spin.pause) {
						needDivider = true
						last = 0
					}
					translations.flush()
					spin.resume("")
				}
			}
			var activeAgents, doneAgents int
			var lastSteps []activity.Step
			workers = newWorkerTracker(c.currentTime)
			runningTools := map[int]activity.Kind{}
			// End events carry no input, so remember it from the start.
			toolInputs := map[int]string{}
			toolErrors := map[int]string{}
			shownInputs := map[int]bool{}
			syncWorkersDock := func() {
				if panel != nil {
					panel.setWorkerLines(workers.dockLines(st, c.width()))
				}
				statusMu.Lock()
				syncWorkerProgramStatus(c.Err, c.ANSI, workers, lastWorkerStatus)
				statusMu.Unlock()
			}
			stepCalls := 0
			syncStepDock := func(steps []activity.Step) {
				if panel != nil {
					panel.setStepLine(formatStepDockLine(st, steps, stepDetail(stepCalls, activeAgents), c.width()))
				}
			}
			h.Activity = func(e activity.Event) {
				if e.Tool == "update_steps" && e.Delta {
					if steps, ok := activity.DecodeSteps(e.Output); ok {
						if c.OnSteps != nil {
							c.OnSteps(steps)
						}
						if thoughts.flush(spin.pause) {
							needDivider = true
						}
						spin.pause()
						if panel != nil {
							stepCalls = 0
							syncStepDock(steps)
							renderStepDelta(c.Err, st, lastSteps, steps, c.width())
						} else {
							renderStepChecklist(c.Err, st, steps, c.width())
						}
						if e.StepWarnings != "" {
							c.showGoalWarnings(strings.Split(e.StepWarnings, "\n"))
						}
						lastSteps = steps
						if st.on {
							needDivider = true
						}
						doneSteps, totalSteps, active := activity.StepSummary(steps)
						prog := -1
						if totalSteps > 0 {
							prog = doneSteps * 100 / totalSteps
						}
						statusMu.Lock()
						stepsProgress = prog
						statusMu.Unlock()
						if active != "" {
							spin.setPhase(truncateCells(active, 32), "")
							emitRootStatus(statusWorking, "", active, prog)
						} else {
							spin.resume("")
							emitRootStatus(statusWorking, "", "Working", prog)
						}
					}
					return
				}
				if e.Tool == "delegate_fallback" && e.Delta {
					workers.observe(e)
					syncWorkersDock()
					if st.on && e.Output != "" {
						spin.pause()
						fmt.Fprintf(c.Err, "  %s %s\n", st.yellow("↻"), st.yellow("Fallback: "+field(e.Output)))
						spin.resume("")
					}
					return
				}
				if e.Reconnecting() {
					workers.observe(e)
					syncWorkersDock()
					msg := field(e.Output)
					if e.Parent != 0 {
						msg = field(e.Agent) + ": " + msg
					}
					if e.Output != "" {
						if thoughts.flush(spin.pause) {
							needDivider = true
						}
						spin.pause()
						fmt.Fprintf(c.Err, "  %s %s\n", st.yellow("↻"), st.yellow(msg))
					}
					switch {
					case e.Parent != 0:
						spin.resume("")
					case e.Output != "":
						spin.setPhase("Reconnecting", "")
					default:
						spin.setPhase("Thinking", "")
					}
					return
				}
				if e.Parent != 0 && e.Tool == "thinking" && e.Delta {
					workers.observe(e)
					syncWorkersDock()
					if workers.activeCount() >= 2 && !c.Verbose {
						return
					}
					if e.Output != "" && st.on && !c.HideThinking {
						spin.pause()
						if thoughts.flush(nil) {
							needDivider = true
						}
						render := func(text string) string {
							var b strings.Builder
							writeChildThought(&b, st, e.Agent, text, e.Narration, c.width())
							return b.String()
						}
						if rows := render(e.Output); rows != "" {
							at := show(rows, "", render)
							needDivider = true
							last = e.Parent
							translations.add(e.Parent, passage{field(e.Agent), e.Output, true, at, at})
						}
						spin.resume("")
					}
					return
				}
				if e.Output != "" {
					if summary := extractErrorSummary(e.Output); summary != "" {
						toolErrors[e.Item.Number] = summary
					}
				}
				if e.Delta && !c.Verbose {
					return
				}
				if e.Item.State == activity.Failed && e.Output == "" {
					e.Output = toolErrors[e.Item.Number]
				}
				if e.Subject != "" {
					e.Input = e.Subject
				}
				if e.Input != "" {
					toolInputs[e.Item.Number] = e.Input
				} else {
					e.Input = toolInputs[e.Item.Number]
				}
				if e.Parent == 0 && e.Agent == "" {
					e.Agent = runner
				}
				workers.observe(e)
				syncWorkersDock()
				if thoughts.flush(spin.pause) {
					needDivider = true
					last = 0
				}
				translations.flush()
				// A child can finish at any time, even inside a reply.
				if e.Parent == 0 && e.Item.Kind != activity.Delegate {
					settle()
				}
				thoughts.resetBlock()
				spin.pause()
				progress = true
				tagTarget := e.Parent
				if e.Item.Kind == activity.Delegate {
					tagTarget = e.Item.Number
				}
				var actBuf strings.Builder
				c.progressWithTag(&actBuf, e, &last, shownInputs, workers.tagFor(st, tagTarget))
				if actBuf.Len() != 0 {
					fmt.Fprint(c.Err, actBuf.String())
					if st.on {
						needDivider = true
					}
				}
				if e.Item.Kind == activity.Delegate {
					if e.Item.State == activity.Running {
						activeAgents++
					} else if activeAgents > 0 {
						activeAgents--
						if activeAgents > 0 {
							doneAgents++
						} else {
							doneAgents = 0
						}
					}
				}
				if e.Parent == 0 && e.Item.Kind != activity.Delegate && e.Item.State == activity.Running {
					stepCalls++
				}
				syncStepDock(lastSteps)
				if e.Item.State == activity.Running {
					runningTools[e.Item.Number] = e.Item.Kind
				} else {
					delete(runningTools, e.Item.Number)
					delete(toolInputs, e.Item.Number)
					delete(toolErrors, e.Item.Number)
					delete(shownInputs, e.Item.Number)
				}
				statusMu.Lock()
				prog := stepsProgress
				statusMu.Unlock()
				switch {
				case activeAgents > 0:
					detail := parallelAgentDetail(activeAgents, doneAgents)
					spin.setPhase("Delegating", detail)
					emitRootStatus(statusWorking, "", "Delegating ("+detail+")", prog)
				case e.Item.State == activity.Running:
					verb := phaseVerb(e.Item.Kind)
					if e.Tool != "" && (e.Item.Kind == activity.Other || e.Item.Kind == activity.MCP) {
						verb = "Running " + eventLabel(e)
					}
					spin.setPhase(verb, "")
					emitRootStatus(statusWorking, "", verb, prog)
				case len(runningTools) > 0:
					for _, k := range runningTools {
						verb := phaseVerb(k)
						spin.setPhase(verb, "")
						emitRootStatus(statusWorking, "", verb, prog)
						break
					}
				default:
					spin.setPhase("Thinking", "")
					emitRootStatus(statusWorking, "", "Thinking", prog)
				}
			}
		}
		if c.activityMode() != "final" {
			h.Text = func(text string) {
				if thoughts.flush(spin.pause) {
					needDivider = true
				}
				spin.pause()
				last = 0
				translations.flush()
				if text != "" {
					emitDivider()
					streaming = true
				}
				spin.addOutputBytes(len(text))
				streamed.WriteString(text)
				md.Write(text)
				panel.setUnfinished(lineTail(md.buf.String()))
				if st.on {
					spin.setPhase("Responding", "")
				}
				statusMu.Lock()
				prog := stepsProgress
				statusMu.Unlock()
				emitRootStatus(statusWorking, "", "Responding", prog)
			}
		}
	}
	callCtx := ctx
	var interrupted atomic.Bool
	var pressed <-chan struct{}
	if panel != nil {
		pressed = panel.interrupt
	}
	if (c.Interrupts != nil || pressed != nil) && !machine && (q.Op == host.Send && !q.Detach || q.Op == host.Follow) {
		drainInterrupts(c.Interrupts)
		var cancelCall context.CancelFunc
		callCtx, cancelCall = context.WithCancel(ctx)
		callDone := make(chan struct{})
		watchDone := make(chan struct{})
		go func() {
			defer close(watchDone)
			select {
			case <-callDone:
				return
			case <-ctx.Done():
				return
			case <-c.Interrupts:
			case <-pressed:
			}
			interrupted.Store(true)
			spin.pause()
			fmt.Fprintln(c.Err, c.style().dim("Stopping…"))
			if q.Op == host.Follow && (panel == nil || !panel.hasQueued()) {
				cancelCall()
				return
			}
			runMu.Lock()
			th, key := runThread, runKey
			runMu.Unlock()
			if th != "" && key != "" && c.API != nil {
				stopCtx, stopCancel := context.WithTimeout(ctx, 3*time.Second)
				_, stopErr := c.API.Call(stopCtx, host.Request{Op: host.Stop, Thread: th, Key: key}, host.Events{})
				stopCancel()
				if stopErr != nil {
					cancelCall()
					return
				}
			} else {
				cancelCall()
				return
			}
			grace := time.NewTimer(1500 * time.Millisecond)
			defer grace.Stop()
			select {
			case <-callDone:
			case <-ctx.Done():
			case <-c.Interrupts:
				cancelCall()
			case <-pressed:
				cancelCall()
			case <-grace.C:
				cancelCall()
			}
		}()
		defer func() {
			close(callDone)
			<-watchDone
			cancelCall()
			drainInterrupts(c.Interrupts)
		}()
	}
	if translations != nil {
		h = lockEvents(h, &screen)
	}
	r, err := c.API.Call(callCtx, q, h)
	late := translations != nil && c.late != nil && panel != nil && err == nil && !interrupted.Load()
	screen.Lock()
	if !late || !panel.waiting() {
		showTranslations(false)
	}
	ended = true
	screen.Unlock()
	if !late {
		translations.stop()
		defer translations.wait()
	}
	spin.stop()
	if thoughts.flush(nil) {
		needDivider = true
	}
	if streamed.Len() != 0 {
		flushText()
	}
	showGoals()
	showProblem()
	if late {
		translations.flush()
		c.late.add(translations)
	}
	if err != nil {
		if !machine && (q.Op == host.Send && !q.Detach || q.Op == host.Follow) {
			statusMu.Lock()
			hasWorkers := len(lastWorkerStatus) > 0
			statusMu.Unlock()
			if hasWorkers {
				emitProgramStatus(c.Err, c.ANSI, statusClear, "worker", "", "", "", -1)
			}
			if interrupted.Load() && ctx.Err() == nil {
				setWindowTitle(c.Err, c.ANSI, "idle", titleLabel)
				emitRootStatus(statusIdle, "", "", -1)
				return r, errTurnInterrupted
			}
			setWindowTitle(c.Err, c.ANSI, "error", titleLabel)
			emitRootStatus(statusError, "", err.Error(), -1)
		}
		return r, err
	}
	if !machine && (q.Op == host.Send && !q.Detach || q.Op == host.Follow) {
		statusMu.Lock()
		hasWorkers := len(lastWorkerStatus) > 0
		statusMu.Unlock()
		if hasWorkers {
			emitProgramStatus(c.Err, c.ANSI, statusClear, "worker", "", "", "", -1)
		}
		setWindowTitle(c.Err, c.ANSI, "idle", titleLabel)
		elapsed := c.currentTime().Sub(turnStarted)
		if r.Outcome != nil && r.Outcome.Turn.Status == domain.Failed {
			emitRootStatus(statusError, "", "Turn failed", -1)
			notifyTerminal(c.Err, c.ANSI && c.Interactive && !c.NoColor, "hive: turn failed")
		} else {
			emitRootStatus(statusDone, "", "Turn completed", -1)
			if elapsed >= 15*time.Second {
				notifyTerminal(c.Err, c.ANSI && c.Interactive && !c.NoColor, "hive: turn completed")
			}
		}
	}
	if !responseMatches(q, r) {
		return host.Response{}, usecase.ErrChanged
	}
	if machine {
		return r, json.NewEncoder(c.Out).Encode(payload(q.Op, r))
	}
	if r.Outcome != nil {
		// Followers and clients without live notices learn the decision
		// from the committed turn. An old receipt is not a new proposal.
		t := r.Outcome.Turn
		if h.Goal != nil && !r.Outcome.Replayed && t.GoalNotice != "" && announced != (goalNotice{t.GoalNotice, t.GoalReason, t.GoalRevision}) {
			h.Goal(t.GoalNotice, t.GoalReason, t.GoalRevision)
		}
		log := r.Outcome.Turn.Reply.Activity
		if !progress {
			c.pastActivity(c.Err, log, false)
		} else if log.Limited {
			fmt.Fprintln(c.Err, "  showing first 256 tool calls")
		}
	}
	if r.Outcome != nil && streamed.Len() == 0 && r.Outcome.Turn.Reply.Text != "" {
		emitDivider()
	}
	c.renderWithNote(q.Op, r, streamed.String(), workers.summaryNote())
	return r, nil
}

func payload(op host.Op, r host.Response) any {
	switch op {
	case host.Models:
		return r.Models
	case host.Compact:
		return map[string]int{"compacted": r.Compacted}
	case host.Inspect:
		return map[string]string{"output": r.Output}
	case host.Steer:
		return r.Steered
	case host.Status:
		return r.Status
	case host.Enqueue:
		return r.Enqueued
	case host.Queue:
		return r.Queue
	case host.Send, host.Follow:
		if r.Accepted != nil {
			return r
		}
		return r.Outcome
	case host.List:
		if r.Threads == nil {
			return []domain.Thread{}
		}
		return r.Threads
	case host.Show, host.Context:
		return r.Timeline
	case host.Notes:
		return r.Memory
	case host.Usage:
		if r.Report != nil {
			return r.Report
		}
		if r.Usage == nil {
			return []usecase.Observation{}
		}
		return r.Usage
	}
	return map[string]bool{"ok": true}
}

func target(v policy.Target) string {
	if v.Model == "" {
		return field(v.Provider)
	}
	return field(v.Provider) + "/" + field(v.Model)
}

func parallelAgentDetail(active, done int) string {
	label := fmt.Sprintf("%d agents", active)
	if active == 1 {
		label = "1 agent"
	}
	if done > 0 {
		return fmt.Sprintf("%s · %d done", label, done)
	}
	return label
}

func (c Client) render(op host.Op, r host.Response, streamed string) {
	c.renderWithNote(op, r, streamed, "")
}

func (c Client) renderWithNote(op host.Op, r host.Response, streamed, workerNote string) {
	w := c.Out
	st := c.style()
	switch op {
	case host.Models:
		renderModels(w, *r.Models)
	case host.Inspect:
		if r.Output != "" {
			fmt.Fprintln(w, st.diffText(r.Output))
		}
	case host.Steer:
		v := r.Steered
		fmt.Fprintf(w, "[%s] request=%s  steer=%s  %s\n", field(v.Thread), field(v.Run), field(v.Key), field(string(v.Delivery)))
	case host.Status:
		renderStatusStyled(w, r.Status, time.Now(), st)
	case host.Enqueue:
		v := r.Enqueued
		label := "queued"
		switch {
		case !v.Waiting:
			label = "accepted"
		case v.Paused:
			label = "paused"
		case v.Replayed:
			label = "already queued"
		}
		fmt.Fprintf(w, "[%s] %s  request=%s\n", field(v.Thread), st.cyan(label), field(v.Key))
	case host.Queue:
		renderQueue(w, r.Queue)
	case host.List:
		renderThreadsStyled(w, r.Threads, st)
	case host.Send, host.Follow:
		if r.Accepted != nil {
			fmt.Fprintf(w, "[%s] %s  request=%s\n", field(r.Accepted.Thread), st.cyan("accepted"), field(r.Accepted.Key))
			return
		}
		c.renderTurnWithNote(r.Outcome, streamed, workerNote)
	case host.Show, host.Context:
		c.renderTimeline(op, r.Timeline, r.Pending)
	case host.Notes:
		renderNotes(w, r.Memory)
	case host.Usage:
		if r.Report != nil {
			renderReport(w, *r.Report)
			return
		}
		if len(r.Usage) == 0 {
			fmt.Fprintln(w, "No usage records yet")
		}
		now := time.Now()
		for _, u := range r.Usage {
			renderUsageStyled(w, u, now, st)
		}
	case host.Stop:
		fmt.Fprintln(w, "Stop requested")
	case host.Rewind:
		fmt.Fprintln(w, "Rewound conversation (use /context to view)")
	case host.Compact:
		fmt.Fprintf(w, "Next turn will compact %d prior turns (full log in /history)\n", r.Compacted)
	case host.Clear:
		fmt.Fprintln(w, "Next turn starts a fresh session (history preserved)")
	default:
		fmt.Fprintln(w, "Updated")
	}
}
