package terminal

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

const (
	busyPollInterval   = 25 * time.Millisecond
	busySteerGrace     = time.Second
	busySteerProbeGap  = 150 * time.Millisecond
	busySteerTimeout   = 5 * time.Second
	busySteerStopGrace = 2 * time.Second
)

const providerSteerClosedErr = "turn is finished or another steering request is pending"

type busyItem struct {
	key          string
	text         string
	queuedAt     time.Time
	fallbackOnly bool
}

type busyQueueOptions struct {
	thread     string
	run        string
	planMode   bool
	dangerous  bool
	allowSteer bool
	pending    []string // queued before this turn started
	onSteered  func(text string)
	asides     *asides
	budget     int // for the history of side questions
}

type busyQueueControl struct {
	stopSteer func()
	stop      func() []string
	steered   func() []string
}

type steerOutcome int

const (
	steerDelivered steerOutcome = iota
	steerRetryLater
	steerRejected
	steerUncertain
)

type busyQueue struct {
	panel      *busyComposer
	mu         sync.Mutex
	readMu     sync.Mutex
	paused     atomic.Bool
	stopping   atomic.Bool
	items      []busyItem
	steered    []string
	notices    []string
	thread     string
	run        string
	noSteerRun string
	grace      time.Duration
	wake       chan struct{}
	asides     *asides
	ask        func(thread, question string) string
	// recalled holds the original messages moved into the input box so
	// requeue preserves their borders. Only the input loop uses it.
	recalled []string
}

// interruptedInput is the context key of the input box, if any, that a dialog
// interrupts. A dialog prints below the box and so does not have it otherwise.
type interruptedInput struct{}

// pause leaves the terminal to a dialog. The keys typed before it still go to
// the input box.
func (b *busyQueue) pause(ready func() bool) {
	b.paused.Store(true)
	b.readMu.Lock()
	if b.panel != nil {
		b.panel.poll(ready, false, b)
		b.panel.suspend()
	}
}

func (b *busyQueue) resume() {
	if b.panel != nil {
		b.panel.resume()
	}
	b.paused.Store(false)
	b.readMu.Unlock()
}

func (b *busyQueue) notifyWake() {
	select {
	case b.wake <- struct{}{}:
	default:
	}
}

func (b *busyQueue) setRun(thread, run string) {
	if thread == "" || run == "" {
		return
	}
	b.mu.Lock()
	changed := b.thread != thread || b.run != run
	if changed {
		b.thread, b.run = thread, run
		if b.noSteerRun != "" && b.noSteerRun != run {
			b.noSteerRun = ""
		}
	}
	b.mu.Unlock()
	if changed {
		b.notifyWake()
	}
}

// intercept handles the input that must not wait for the end of the turn.
func (b *busyQueue) intercept(line string) bool {
	if cmd, question := split(line); cmd == "/btw" && b.ask != nil {
		b.mu.Lock()
		thread := b.thread
		b.mu.Unlock()
		b.addNotice(b.ask(thread, question))
		return true
	}
	return b.rejectShell(line)
}

// Refuse shell input before batching. A rejected command must not be
// sent to a model or cause an unrelated follow-up to be discarded.
func (b *busyQueue) rejectShell(line string) bool {
	if !strings.HasPrefix(line, "!") {
		return false
	}
	b.addNotice("Refused to run '!' command while busy. Type it when idle.\n")
	return true
}

func (b *busyQueue) push(line string) int {
	b.mu.Lock()
	b.items = append(b.items, busyItem{key: newID(), text: line, queuedAt: time.Now()})
	n := len(b.items)
	b.mu.Unlock()
	b.notifyWake()
	return n
}

// recall moves all queued messages into the input as one text.
func (b *busyQueue) recall() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	texts := make([]string, len(b.items))
	for i, item := range b.items {
		texts[i] = item.text
	}
	if len(texts) == 0 || !b.panel.form.Recall(strings.Join(texts, "\n")) {
		return false
	}
	b.recalled = texts
	b.items = nil
	return true
}

// requeue puts an edited text back, keeping original message borders when
// unchanged and splitting edited text only on commands that were originally
// queued as commands.
func (b *busyQueue) requeue(text string) {
	recalled := b.recalled
	b.recalled = nil
	for _, part := range splitRecalledCommands(text, recalled) {
		if part = strings.TrimSpace(part); part != "" && !b.intercept(part) {
			b.push(part)
		}
	}
}

func splitRecalledCommands(text string, recalled []string) []string {
	if text == strings.TrimSpace(strings.Join(recalled, "\n")) {
		return recalled
	}
	lines := strings.Split(text, "\n")
	if sameBorders(lines, recalled) {
		return splitLines(lines, recalled)
	}
	var parts []string
	rest := text
	consumedLines := 0
	origLine := 0
	for _, orig := range recalled {
		origLines := strings.Count(orig, "\n") + 1
		if isCommand(orig) {
			if start, end, ok := findRecalledCommand(rest, orig, max(0, origLine-consumedLines)); ok {
				if before := strings.TrimSpace(rest[:start]); before != "" {
					parts = append(parts, before)
				}
				parts = append(parts, rest[start:end])
				if end < len(rest) && rest[end] == '\n' {
					end++
				}
				consumedLines += strings.Count(rest[:end], "\n")
				rest = rest[end:]
			}
		}
		origLine += origLines
	}
	if tail := strings.TrimSpace(rest); tail != "" {
		parts = append(parts, tail)
	}
	return parts
}

// sameBorders reports an edit within the lines that did not move a command,
// except to the place of another one.
func sameBorders(lines, recalled []string) bool {
	was := strings.Split(strings.Join(recalled, "\n"), "\n")
	if len(lines) != len(was) {
		return false
	}
	commands := map[int]bool{} // by their first line
	pos := 0
	for _, orig := range recalled {
		commands[pos] = isCommand(orig)
		pos += strings.Count(orig, "\n") + 1
	}
	for from, isCmd := range commands {
		for to, line := range lines {
			if isCmd && lines[from] != was[from] && line == was[from] && line != was[to] && !commands[to] {
				return false
			}
		}
	}
	return true
}

// splitLines gives each recalled item its former lines. Messages next to each
// other become one, like after any other edit.
func splitLines(lines, recalled []string) []string {
	var parts []string
	for i, orig := range recalled {
		n := strings.Count(orig, "\n") + 1
		part := strings.Join(lines[:n], "\n")
		lines = lines[n:]
		if i > 0 && !isCommand(orig) && !isCommand(recalled[i-1]) {
			parts[len(parts)-1] += "\n" + part
		} else {
			parts = append(parts, part)
		}
	}
	return parts
}

func commandName(line string) string {
	if !isCommand(line) {
		return ""
	}
	if i := strings.IndexAny(line, " \t\r\n"); i >= 0 {
		return line[:i]
	}
	return line
}

// findRecalledCommand matches an unchanged recalled command block or one whose
// arguments were edited in place, preferring the line nearest targetLine so an
// identical slash-prefixed line inside another message is not split.
func findRecalledCommand(s, orig string, targetLine int) (start, end int, ok bool) {
	cmd := commandName(orig)
	origLines := strings.Count(orig, "\n") + 1
	bestStart, bestEnd, bestDist, bestExact := -1, -1, -1, false
	line := 0
	for pos := 0; pos <= len(s); {
		lineEnd := len(s)
		if nl := strings.IndexByte(s[pos:], '\n'); nl >= 0 {
			lineEnd = pos + nl
		}
		exact := strings.HasPrefix(s[pos:], orig) && (pos+len(orig) == len(s) || s[pos+len(orig)] == '\n')
		matched := exact
		candEnd := pos + len(orig)
		if !exact && cmd != "" && commandName(s[pos:lineEnd]) == cmd {
			matched = true
			candEnd = advanceLines(s, pos, origLines)
		}
		if matched {
			dist := line - targetLine
			if dist < 0 {
				dist = -dist
			}
			if bestStart < 0 || dist < bestDist || (dist == bestDist && exact && !bestExact) {
				bestStart, bestEnd, bestDist, bestExact = pos, candEnd, dist, exact
			}
		}
		if lineEnd == len(s) {
			break
		}
		pos = lineEnd + 1
		line++
	}
	return bestStart, bestEnd, bestStart >= 0
}

func advanceLines(s string, pos, lines int) int {
	end := pos
	for i := range lines {
		nl := strings.IndexByte(s[end:], '\n')
		if nl < 0 {
			return len(s)
		}
		end += nl
		if i+1 < lines {
			end++
		}
	}
	return end
}

func latestPreview(items []busyItem) string {
	if len(items) == 0 {
		return ""
	}
	return truncateCells(field(lineinput.CollapseImages(items[len(items)-1].text)), 80)
}

func (b *busyQueue) latest() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return latestPreview(b.items)
}

func (b *busyQueue) waiting() (int, string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.items), latestPreview(b.items)
}

func (b *busyQueue) drain() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.items) == 0 {
		return nil
	}
	out := make([]string, len(b.items))
	for i, item := range b.items {
		out[i] = item.text
	}
	b.items = nil
	return out
}

func (b *busyQueue) steeredTexts() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.steered) == 0 {
		return nil
	}
	out := make([]string, len(b.steered))
	copy(out, b.steered)
	return out
}

func (b *busyQueue) recordSteered(text string) {
	b.mu.Lock()
	b.steered = append(b.steered, text)
	b.mu.Unlock()
}

func (b *busyQueue) addNotice(msg string) {
	b.mu.Lock()
	b.notices = append(b.notices, msg)
	b.mu.Unlock()
}

func (b *busyQueue) flushNotices(w io.Writer) {
	if w == nil {
		return
	}
	b.mu.Lock()
	pending := b.notices
	b.notices = nil
	b.mu.Unlock()
	pending = append(pending, b.asides.take()...)
	for _, msg := range pending {
		_, _ = io.WriteString(w, msg)
	}
}

// isCommand reports a line naming a slash command. No command name contains a
// second slash, so an absolute file path starts an ordinary message.
func isCommand(line string) bool {
	rest, ok := strings.CutPrefix(line, "/")
	if i := strings.IndexAny(rest, " \t\r\n"); i >= 0 {
		rest = rest[:i]
	}
	return ok && !strings.Contains(rest, "/")
}

// nextQueued takes the messages up to the next slash command as one prompt.
// A command runs by itself and never becomes part of a message.
func nextQueued(queued []string) (string, []string) {
	n := 1
	for !isCommand(queued[0]) && n < len(queued) && !isCommand(queued[n]) {
		n++
	}
	return strings.Join(queued[:n], "\n"), queued[n:]
}

func canAutoSteerText(text string) bool {
	return text != "" && !isCommand(text) && !strings.HasPrefix(text, "//") && !strings.HasPrefix(text, "!") && !strings.HasPrefix(text, `\!`) && domain.ValidatePrompt(text) == nil
}

func (b *busyQueue) peekCandidate(now time.Time) (thread, run string, item busyItem, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.thread == "" || b.run == "" || b.noSteerRun == b.run || len(b.items) == 0 {
		return "", "", busyItem{}, false
	}
	head := b.items[0]
	if head.fallbackOnly || !canAutoSteerText(head.text) || now.Sub(head.queuedAt) < b.grace {
		return "", "", busyItem{}, false
	}
	return b.thread, b.run, head, true
}

// claimCandidate enforces lock order (panel.mu -> bq.mu) so auto-steer never
// races with composer recall or queue drain.
func (b *busyQueue) claimCandidate(thread, run, key string) (busyItem, bool) {
	if b.panel != nil {
		b.panel.mu.Lock()
		defer b.panel.mu.Unlock()
		if b.panel.form.Recalling() {
			return busyItem{}, false
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.paused.Load() || b.stopping.Load() || b.thread != thread || b.run != run || b.noSteerRun == run {
		return busyItem{}, false
	}
	if len(b.items) == 0 || b.items[0].key != key || b.items[0].fallbackOnly {
		return busyItem{}, false
	}
	item := b.items[0]
	b.items = b.items[1:]
	if b.panel != nil {
		b.panel.syncQueueLocked(len(b.items), latestPreview(b.items))
	}
	return item, true
}

func (b *busyQueue) restoreCandidate(item busyItem, markFallback bool, disableRun string) {
	if b.panel != nil {
		b.panel.mu.Lock()
		defer b.panel.mu.Unlock()
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if markFallback {
		item.fallbackOnly = true
	}
	if disableRun != "" && b.run == disableRun {
		b.noSteerRun = disableRun
	}
	b.items = append([]busyItem{item}, b.items...)
	if b.panel != nil {
		b.panel.syncQueueLocked(len(b.items), latestPreview(b.items))
	}
}

func (b *busyQueue) disableSteerForRun(run string) {
	b.mu.Lock()
	if run != "" && b.run == run {
		b.noSteerRun = run
	}
	b.mu.Unlock()
}

func matchesSteerErr(err, target error) bool {
	return err != nil && (errors.Is(err, target) || err.Error() == target.Error())
}

func classifySteerResult(req host.Request, res host.Response, err error) steerOutcome {
	if err == nil {
		if res.Steered != nil && responseMatches(req, res) {
			switch res.Steered.Delivery {
			case agent.Accepted, agent.Queued:
				return steerDelivered
			case agent.Rejected:
				return steerRejected
			}
		}
		return steerUncertain
	}
	if res.Steered != nil && res.Steered.Delivery == agent.Rejected {
		return steerRejected
	}
	switch {
	case matchesSteerErr(err, usecase.ErrSteerBusy), matchesSteerErr(err, usecase.ErrSteerUnavailable):
		return steerRetryLater
	case matchesSteerErr(err, domain.ErrStale),
		matchesSteerErr(err, domain.ErrSteerLimit),
		matchesSteerErr(err, usecase.ErrAttachmentDelivery),
		err.Error() == providerSteerClosedErr:
		return steerRejected
	default:
		return steerUncertain
	}
}

func bufferedBytes(in lineReader) int {
	if r, ok := in.(*lineinput.Reader); ok {
		return r.Buffered()
	}
	return 0
}

// startBusyQueue polls stdin without blocking while a foreground turn is
// executing so users can type and submit follow-up messages mid-turn.
// Approval and question callbacks synchronously pause polling so they never
// race with stdin.
func (c Client) startBusyQueue(ctx context.Context, in lineReader, base host.Events, onQueued func(count int, text string)) (host.Events, func() []string) {
	ev, ctrl := c.startBusyQueueWithOptions(ctx, in, base, onQueued, busyQueueOptions{allowSteer: true})
	return ev, ctrl.stop
}

func (c Client) startBusyQueueWithOptions(ctx context.Context, in lineReader, base host.Events, onQueued func(count int, text string), opts busyQueueOptions) (host.Events, busyQueueControl) {
	noop := busyQueueControl{
		stopSteer: func() {},
		stop:      func() []string { return opts.pending },
		steered:   func() []string { return nil },
	}
	if c.HasInput == nil || in == nil {
		return base, noop
	}
	bq := &busyQueue{
		panel:  c.composer(),
		thread: opts.thread,
		run:    opts.run,
		grace:  busySteerGrace,
		wake:   make(chan struct{}, 1),
		asides: opts.asides,
	}
	if opts.asides != nil {
		if bq.panel != nil {
			bq.panel.attach(opts.asides)
		}
		bq.ask = func(thread, question string) string {
			if refusal := c.askAside(ctx, opts.asides, usecase.Submit{Thread: thread, Text: question, HistoryBudget: opts.budget}); refusal != "" {
				return c.overSpinner(refusal)
			}
			if opts.asides.isOpen() {
				return ""
			}
			return c.overSpinner(c.style().cyan("  ? btw: "+previewBusyText(question)) + "\n")
		}
	}
	for _, text := range opts.pending {
		bq.push(text)
	}
	if bq.panel != nil && len(opts.pending) > 0 {
		bq.panel.mu.Lock()
		bq.panel.syncQueueLocked(len(opts.pending), bq.latest())
		bq.panel.mu.Unlock()
	}
	wrapped := base
	origStarted := base.Started
	wrapped.Started = func(thread, key string) {
		bq.setRun(thread, key)
		if origStarted != nil {
			origStarted(thread, key)
		}
	}
	if base.Confirm != nil {
		origConfirm := base.Confirm
		wrapped.Confirm = func(ctx context.Context, a agent.Approval) agent.Decision {
			bq.pause(c.HasInput)
			defer bq.resume()
			return origConfirm(context.WithValue(ctx, interruptedInput{}, bq.panel), a)
		}
	}
	if base.Input != nil {
		origInput := base.Input
		wrapped.Input = func(ctx context.Context, q agent.Question) []string {
			bq.pause(c.HasInput)
			defer bq.resume()
			return origInput(context.WithValue(ctx, interruptedInput{}, bq.panel), q)
		}
	}

	pollCtx, cancelPoll := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(busyPollInterval)
		defer tick.Stop()
		resize := c.Resize
		for {
			select {
			case <-pollCtx.Done():
				return
			case <-tick.C:
				if bq.paused.Load() || pollCtx.Err() != nil {
					continue
				}
				bq.readMu.Lock()
				if bq.paused.Load() || pollCtx.Err() != nil {
					bq.readMu.Unlock()
					continue
				}
				bq.flushNotices(c.Err)
				if bq.panel != nil {
					resized := false
					select {
					case _, ok := <-resize:
						resized = ok
						if !ok {
							resize = nil
						}
					default:
					}
					bq.panel.poll(c.HasInput, resized, bq)
					bq.panel.replaceLate(c.late)
					bq.readMu.Unlock()
					continue
				}
				ready := bufferedBytes(in) > 0 || c.HasInput()
				if !ready {
					bq.readMu.Unlock()
					continue
				}
				line, err := in.ReadLine(pollCtx)
				bq.readMu.Unlock()
				if err != nil {
					return
				}
				trimmed := strings.TrimSpace(line)
				if trimmed == "" || bq.intercept(trimmed) {
					continue
				}
				n := bq.push(trimmed)
				if onQueued != nil {
					onQueued(n, trimmed)
				}
			}
		}
	}()

	steerDone := make(chan struct{})
	steerCallCtx, cancelSteerCall := context.WithCancel(ctx)
	if opts.allowSteer && c.API != nil {
		go c.runBusySteer(pollCtx, steerCallCtx, bq, opts, steerDone)
	} else {
		close(steerDone)
	}

	stopSteer := func() {
		bq.stopping.Store(true)
	}
	stop := func() []string {
		bq.stopping.Store(true)
		cancelPoll()
		<-done
		select {
		case <-steerDone:
		default:
			timer := time.NewTimer(busySteerStopGrace)
			select {
			case <-steerDone:
				timer.Stop()
			case <-timer.C:
				cancelSteerCall()
				<-steerDone
			}
		}
		cancelSteerCall()
		bq.flushNotices(c.Err)
		if bq.panel != nil {
			bq.panel.suspend()
		}
		return bq.drain()
	}
	return wrapped, busyQueueControl{
		stopSteer: stopSteer,
		stop:      stop,
		steered:   bq.steeredTexts,
	}
}

func (c Client) runBusySteer(pollCtx, steerCallCtx context.Context, bq *busyQueue, opts busyQueueOptions, done chan struct{}) {
	defer close(done)
	tick := time.NewTicker(busyPollInterval)
	defer tick.Stop()
	var nextProbe time.Time
	for {
		select {
		case <-pollCtx.Done():
			return
		case <-bq.wake:
		case <-tick.C:
		}
		if pollCtx.Err() != nil || bq.stopping.Load() || bq.paused.Load() {
			continue
		}
		if bq.panel != nil && bq.panel.isRecalling() {
			continue
		}
		now := time.Now()
		if !nextProbe.IsZero() && now.Before(nextProbe) {
			continue
		}
		thread, run, candidate, ok := bq.peekCandidate(now)
		if !ok {
			continue
		}
		probeCtx, probeCancel := context.WithTimeout(pollCtx, busySteerTimeout)
		status, err := c.checkedStatus(probeCtx, thread)
		probeCancel()
		if err != nil || status.Thread.Active != run || status.WaitingFor != "" {
			nextProbe = time.Now().Add(busySteerProbeGap)
			continue
		}
		if opts.planMode && !status.Thread.Plan {
			bq.disableSteerForRun(run)
			continue
		}
		if !opts.dangerous && status.Thread.Permission == policy.Bypass {
			bq.disableSteerForRun(run)
			continue
		}
		if !status.CanSteer {
			if c.Capabilities != nil && status.Thread.Target.Provider != "" && !c.Capabilities(status.Thread.Target.Provider).Steer {
				bq.disableSteerForRun(run)
				continue
			}
			nextProbe = time.Now().Add(busySteerProbeGap)
			continue
		}
		item, claimed := bq.claimCandidate(thread, run, candidate.key)
		if !claimed {
			continue
		}
		req := host.Request{
			Op:  host.Steer,
			Key: run,
			Submit: usecase.Submit{
				Key:    item.key,
				Thread: thread,
				Text:   item.text,
			},
		}
		callCtx, callCancel := context.WithTimeout(steerCallCtx, busySteerTimeout)
		res, steerErr := c.API.Call(callCtx, req, host.Events{})
		callCancel()
		switch classifySteerResult(req, res, steerErr) {
		case steerDelivered:
			bq.recordSteered(item.text)
			if opts.onSteered != nil {
				opts.onSteered(item.text)
			}
			bq.addNotice(c.formatSteerNotice(item.text, false))
			nextProbe = time.Time{}
		case steerRetryLater:
			bq.restoreCandidate(item, false, "")
			nextProbe = time.Now().Add(busySteerProbeGap)
		case steerRejected:
			disableRun := ""
			markFallback := true
			if matchesSteerErr(steerErr, domain.ErrStale) {
				disableRun = run
				markFallback = false
			} else if matchesSteerErr(steerErr, domain.ErrSteerLimit) || steerErr != nil && steerErr.Error() == providerSteerClosedErr {
				disableRun = run
			}
			bq.restoreCandidate(item, markFallback, disableRun)
			nextProbe = time.Now().Add(busySteerProbeGap)
		default:
			bq.disableSteerForRun(run)
			bq.addNotice(c.formatSteerNotice(item.text, true))
			nextProbe = time.Now().Add(busySteerProbeGap)
		}
	}
}

func previewBusyText(text string) string {
	preview := field(lineinput.CollapseImages(text))
	if runes := []rune(preview); len(runes) > 80 {
		return string(runes[:79]) + "…"
	}
	return preview
}

func (c Client) formatSteerNotice(text string, uncertain bool) string {
	st := c.style()
	prefix := ""
	if st.on && c.composer() == nil {
		prefix = "\r\033[2K"
	}
	preview := previewBusyText(text)
	if uncertain {
		return fmt.Sprintf("%s%s\n", prefix, st.yellow(fmt.Sprintf("  ! steer delivery uncertain: %s (check /history before retrying)", preview)))
	}
	return fmt.Sprintf("%s%s\n", prefix, st.green(fmt.Sprintf("  ↳ steered: %s", preview)))
}

func (c Client) announceQueued(count int, text string) {
	st := c.style()
	preview := previewBusyText(text)
	prefix := ""
	if st.on {
		prefix = "\r\033[2K"
	}
	fmt.Fprintf(c.Err, "%s%s\n", prefix, st.cyan(fmt.Sprintf("  ↳ queued (%d): %s", count, preview)))
}
