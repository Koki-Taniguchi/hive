package terminal

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// An aside is one /btw question with what is known of its answer.
type aside struct {
	thread, question string
	started          time.Time
	cancel           context.CancelFunc
	tools            []activity.Event // the latest state of each call
	answer, foot     string
	err              error
	done             bool
}

// asides holds the /btw questions of one session. They run beside the
// foreground turn and can outlive it. A terminal with a composer shows them on
// a card in the place of the input. Otherwise answers wait here until the
// screen can take them.
type asides struct {
	running sync.WaitGroup
	changed chan struct{}

	mu    sync.Mutex
	cards bool
	list  []*aside
	ready []string

	// The card.
	shown    *aside // nil while it is closed
	top      int    // the first visible row of the answer
	rows     int    // of the whole answer, when last drawn
	page     int    // visible rows of it
	pasting  bool
	copied   bool
	revision int
}

func newAsides() *asides {
	return &asides{changed: make(chan struct{}, 1)}
}

func (a *asides) notifyLocked() {
	a.revision++
	select {
	case a.changed <- struct{}{}:
	default:
	}
}

func (a *asides) showLocked(v *aside) {
	a.shown, a.top, a.pasting, a.copied = v, 0, false, false
	a.notifyLocked()
}

// update changes v unless it was dropped meanwhile.
func (a *asides) update(v *aside, change func()) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if slices.Contains(a.list, v) {
		change()
		a.notifyLocked()
	}
}

func (a *asides) dropLocked(v *aside) {
	v.cancel()
	a.list = slices.DeleteFunc(a.list, func(x *aside) bool { return x == v })
}

func (a *asides) pending() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.ContainsFunc(a.list, func(v *aside) bool { return !v.done })
}

func (a *asides) take() []string {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	out := a.ready
	a.ready = nil
	return out
}

func (a *asides) drop() {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, v := range slices.Clone(a.list) {
		if !v.done {
			a.dropLocked(v)
		}
	}
}

// close also waits, so that a CLI run by this process ends before it exits.
func (a *asides) close() {
	a.drop()
	a.running.Wait()
}

// of returns the questions about one conversation, oldest first.
func (a *asides) ofLocked(thread string) []*aside {
	var out []*aside
	for _, v := range a.list {
		if v.thread == thread {
			out = append(out, v)
		}
	}
	return out
}

func (a *asides) earlierLocked(thread string) (out []usecase.AsideExchange) {
	for _, v := range a.ofLocked(thread) {
		if v.done && v.err == nil {
			out = append(out, usecase.AsideExchange{Question: v.question, Answer: v.answer})
		}
	}
	return usecase.RecentAsides(out)
}

// reopen shows the latest question about the conversation again.
func (a *asides) reopen(thread string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	list := a.ofLocked(thread)
	if !a.cards || len(list) == 0 {
		return false
	}
	a.showLocked(list[len(list)-1])
	return true
}

// askAside starts a side question, or returns why it cannot. Without a provider
// the question goes to the model that the conversation uses.
func (c Client) askAside(ctx context.Context, a *asides, q usecase.Submit) string {
	switch {
	case q.Text == "" && a.reopen(q.Thread):
		return ""
	case q.Text == "":
		return "/btw <question>\n"
	case q.Thread == "":
		return "No conversation to ask about yet\n"
	}
	q.Key = newID()
	ctx, cancel := context.WithCancel(ctx)
	v := &aside{thread: q.Thread, question: q.Text, started: time.Now(), cancel: cancel}
	var h host.Events
	a.mu.Lock()
	earlier := a.earlierLocked(q.Thread)
	a.list = append(a.list, v)
	if a.cards {
		h = a.follow(v)
		a.showLocked(v)
	}
	a.mu.Unlock()
	a.running.Go(func() {
		defer cancel()
		r, err := c.API.Call(ctx, host.Request{Op: host.Ask, Submit: q, Earlier: earlier}, h)
		if err == nil && r.Aside == nil {
			err = usecase.ErrChanged
		}
		if err != nil && err.Error() == "unknown operation" {
			err = errors.New("the running hive server is too old for /btw; it is replaced once no turn is running")
		}
		a.update(v, func() {
			v.done, v.err = true, err
			if err == nil {
				v.answer, v.foot = r.Aside.Text, asideFoot(r.Aside, time.Since(v.started))
			}
			if !a.cards {
				a.ready = append(a.ready, c.formatAside(v))
			}
		})
	})
	return ""
}

// follow collects the answer while the model writes it.
func (a *asides) follow(v *aside) host.Events {
	return host.Events{
		Details: true,
		Text:    func(text string) { a.update(v, func() { v.answer += text }) },
		Activity: func(e activity.Event) {
			if e.Delta || e.Parent != 0 {
				return
			}
			a.update(v, func() {
				i := slices.IndexFunc(v.tools, func(x activity.Event) bool { return x.Item.Number == e.Item.Number })
				if i >= 0 {
					v.tools[i].Item = e.Item
					return
				}
				v.tools = append(v.tools, activity.Event{Item: e.Item, Tool: e.Tool, Input: e.Input})
				v.answer = "" // only what follows the last call is the answer
			})
		},
	}
}

func asideFoot(v *usecase.Aside, took time.Duration) string {
	who := v.Target
	if v.Usage.Model != "" {
		who.Model = v.Usage.Model
	}
	foot := shortTarget(target(who)) + " · " + turnElapsed(took)
	if n := v.Usage.Tokens; n != nil {
		foot += " · " + tokenCount(*n) + " tokens"
	}
	return foot
}

// formatAside prints a finished question for a terminal without cards.
func (c Client) formatAside(v *aside) string {
	st := c.style()
	head := "\n" + st.boldCyan("? btw") + " " + st.dim(previewBusyText(v.question)) + "\n"
	if v.err != nil {
		return c.overSpinner(head + st.errorLine(v.err.Error()) + "\n\n")
	}
	return c.overSpinner(head + strings.TrimRight(c.renderMarkdown(v.answer), "\n") + "\n" + st.dim("btw · "+v.foot) + "\n\n")
}

// overSpinner replaces the spinner row, which only a composer draws itself.
func (c Client) overSpinner(text string) string {
	if c.style().on && c.composer() == nil {
		return "\r\033[2K" + text
	}
	return text
}

// finishAsides prints the remaining answers before the editor owns the screen.
func (c Client) finishAsides(ctx context.Context, a *asides) {
	if a.pending() {
		// Ctrl+C belongs to this wait only, neither to the turn nor to the editor.
		drainInterrupts(c.Interrupts)
		defer drainInterrupts(c.Interrupts)
	}
	for {
		waiting := a.pending() // before take, which then misses no answer
		for _, text := range a.take() {
			fmt.Fprint(c.Err, text)
		}
		if !waiting {
			return
		}
		spin := startSpinnerWithWidth(c.Err, c.style(), c.ANSI, "Answering /btw", 0, c.Width)
		dropped := false
		select {
		case <-ctx.Done():
			a.drop()
		case <-c.Interrupts:
			a.drop()
			dropped = true
		case <-a.changed:
		}
		spin.stop()
		if dropped {
			fmt.Fprintln(c.Err, c.style().dim("Cancelled /btw."))
		}
	}
}

// viewAside keeps an open card on the screen between turns. It returns the
// messages that the user sent to the conversation from there.
func (c Client) viewAside(ctx context.Context, in lineReader, a *asides) []string {
	panel := c.composer()
	if panel == nil {
		c.printCard(a)
		return nil
	}
	panel.cardOnly = true
	_, ctrl := c.startBusyQueueWithOptions(ctx, in, host.Events{}, nil, busyQueueOptions{asides: a})
	for a.isOpen() && ctx.Err() == nil {
		select {
		case <-ctx.Done():
		case <-a.changed:
		}
	}
	return ctrl.stop()
}

func (a *asides) isOpen() bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.shown != nil
}

// leave closes a card about another conversation than the current one.
func (a *asides) leave(thread string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if v := a.shown; v != nil && v.thread != thread {
		a.closeLocked()
	}
}

// closeLocked also gives up a question that still runs.
func (a *asides) closeLocked() {
	if !a.shown.done {
		a.dropLocked(a.shown)
	}
	a.showLocked(nil)
}

func (a *asides) isPasting() bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.pasting
}

func (a *asides) endPaste() {
	if a != nil {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.pasting = false
	}
}

// printCard gives up on cards, which the terminal cannot show after all.
func (c Client) printCard(a *asides) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.shown.done {
		a.ready = append(a.ready, c.formatAside(a.shown))
	}
	a.cards = false
	a.showLocked(nil)
}

// stamp changes whenever an open card must be drawn again.
func (a *asides) stamp() (stamp [2]int) {
	if a == nil {
		return stamp
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	stamp[0] = a.revision
	if v := a.shown; v != nil && !v.done {
		stamp[1] = int(time.Since(v.started) / time.Second)
	}
	return stamp
}

// press handles a key while the card is open. It returns a question that
// the user hands over to the conversation.
func (a *asides) press(k lineinput.Key, copyText func(string)) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	v := a.shown
	if a.pasting || k.Kind == lineinput.KeyPasteStart {
		a.pasting = k.Kind != lineinput.KeyPasteEnd
		return ""
	}
	a.copied = false
	defer a.notifyLocked()
	last := max(0, a.rows-a.page)
	switch k.Kind {
	case lineinput.KeyEscape, lineinput.KeyCtrlC:
		a.closeLocked()
	case lineinput.KeyEnter:
		if v.done { // it may still belong to the question
			a.showLocked(nil)
		}
	case lineinput.KeyUp:
		a.top = max(0, a.top-1)
	case lineinput.KeyDown:
		a.top = min(last, a.top+1)
	case lineinput.KeyPageUp:
		a.top = max(0, a.top-a.page)
	case lineinput.KeyPageDown:
		a.top = min(last, a.top+a.page)
	case lineinput.KeyLeft, lineinput.KeyRight:
		list := a.ofLocked(v.thread)
		i := slices.Index(list, v) - 1
		if k.Kind == lineinput.KeyRight {
			i += 2
		}
		if v.done && i >= 0 && i < len(list) {
			a.showLocked(list[i])
		}
	case lineinput.KeyRune:
		switch {
		case !v.done: // the rest of a line typed ahead
		case k.Rune == 'c' && v.err == nil && copyText != nil:
			copyText(v.answer)
			a.copied = true
		case k.Rune == 'f':
			a.showLocked(nil)
			return literalMessage(v.question)
		}
	}
	return ""
}

// literalMessage keeps a question from running as a command.
func literalMessage(text string) string {
	switch {
	case isCommand(text), strings.HasPrefix(text, "//"):
		return "/" + text
	case strings.HasPrefix(text, "!"):
		return `\` + text
	}
	return text
}

// card returns the question, at most limit rows and the key hints of the open
// card. It needs two rows.
func (a *asides) card(c Client, width, limit int) (question string, body []string, hint string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	st, v := c.style(), a.shown
	inner := max(1, width-2)
	c.Width = func() int { return inner }

	var rows []string
	switch {
	case v.err != nil:
		rows = wrapStyled(st.errorLine(v.err.Error()), inner)
	case v.answer != "":
		rows = wrapStyled(strings.TrimRight(c.renderMarkdown(v.answer), "\n"), inner)
	}
	foot := v.foot
	if !v.done {
		foot = fmt.Sprintf("Answering… %ds", int(time.Since(v.started)/time.Second))
	}
	body = asideTools(st, v, inner)
	body = body[max(0, len(body)-max(0, limit-2)):]
	a.rows, a.page = len(rows), min(len(rows), max(1, limit-len(body)-1))
	a.top = min(a.top, a.rows-a.page)
	body = append(body, rows[a.top:a.top+a.page]...)
	if foot != "" {
		body = append(body, st.dim(truncateCells(foot, inner)))
	}
	for i, row := range body {
		body[i] = "  " + row
	}
	return previewBusyText(v.question), body, strings.Join(a.keysLocked(c.CopySelection != nil), " · ")
}

// keysLocked puts the way out first, where a narrow screen still shows it.
func (a *asides) keysLocked(canCopy bool) []string {
	v := a.shown
	keys := []string{"Esc close"}
	if !v.done {
		keys[0] = "Esc cancel"
	}
	if a.rows > a.page {
		keys = append(keys, fmt.Sprintf("↑↓ scroll %d-%d/%d", a.top+1, a.top+a.page, a.rows))
	}
	if !v.done {
		return keys
	}
	if a.copied {
		keys = append(keys, "copied")
	} else if v.err == nil && canCopy {
		keys = append(keys, "c copy")
	}
	keys = append(keys, "f ask in chat")
	if list := a.ofLocked(v.thread); len(list) > 1 {
		keys = append(keys, fmt.Sprintf("←→ %d/%d", slices.Index(list, v)+1, len(list)))
	}
	return keys
}

// asideTools shows the latest calls while the model works, then only a count.
func asideTools(st style, v *aside, width int) []string {
	const latest = 3
	if len(v.tools) == 0 {
		return nil
	}
	if v.done {
		var names []string
		count := map[string]int{}
		for _, e := range v.tools {
			name := toolName(e)
			if count[name]++; count[name] == 1 {
				names = append(names, name)
			}
		}
		for i, name := range names {
			names[i] = fmt.Sprintf("%d %s", count[name], name)
		}
		return []string{st.dim(truncateCells("Tools: "+strings.Join(names, ", "), width))}
	}
	var out []string
	for _, e := range v.tools[max(0, len(v.tools)-latest):] {
		glyph := st.cyan("●")
		switch e.Item.State {
		case activity.Running:
		case activity.Completed:
			glyph = st.green("✓")
		default:
			glyph = st.red("✗")
		}
		out = append(out, glyph+" "+st.dim(truncateCells(toolSummary(e, width), width-2)))
	}
	return out
}

// wrapStyled breaks rendered text between words. The rows keep the styles and
// the indent of their line.
func wrapStyled(text string, width int) (out []string) {
	var f selectionFilter
	for line := range strings.SplitSeq(f.clean(text, true), "\n") {
		whole := wrapSelection(nil, line, math.MaxInt)[0]
		at := len(whole.text) - len(strings.TrimLeft(whole.text, " "))
		if at > width/2 {
			at = 0
		}
		indent := whole.text[:at]
		for i, part := range wrapProse(whole.text[at:], width-at) {
			if i > 0 && whole.text[at] == ' ' {
				at++
			}
			row := selectionRow{text: part}
			for _, s := range whole.spans {
				if lo, hi := max(0, s.start-at), min(len(part), s.end-at); lo < hi {
					row.spans = append(row.spans, selectionStyle{lo, hi, s.sgr})
				}
			}
			at += len(part)
			var b strings.Builder
			row.paint(&b, 0, 0)
			out = append(out, indent+b.String())
		}
	}
	return out
}
