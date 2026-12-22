package terminal

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// asides holds the /btw questions of one session. They run beside the
// foreground turn and can outlive it, so answers wait here until the screen
// can take them.
type asides struct {
	running sync.WaitGroup
	mu      sync.Mutex
	last    int
	calls   map[int]context.CancelFunc
	ready   []string
	changed chan struct{}
}

func newAsides() *asides {
	return &asides{calls: map[int]context.CancelFunc{}, changed: make(chan struct{}, 1)}
}

func (a *asides) start(ctx context.Context, answer func(context.Context) string) {
	ctx, cancel := context.WithCancel(ctx)
	a.mu.Lock()
	a.last++
	id := a.last
	a.calls[id] = cancel
	a.mu.Unlock()
	a.running.Go(func() {
		defer cancel()
		text := answer(ctx)
		a.mu.Lock()
		if _, ok := a.calls[id]; ok { // not dropped meanwhile
			delete(a.calls, id)
			a.ready = append(a.ready, text)
		}
		a.mu.Unlock()
		select {
		case a.changed <- struct{}{}:
		default:
		}
	})
}

func (a *asides) pending() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.calls) > 0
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
	for _, cancel := range a.calls {
		cancel()
	}
	clear(a.calls)
}

// close also waits, so that a CLI run by this process ends before it exits.
func (a *asides) close() {
	a.drop()
	a.running.Wait()
}

// askAside starts a side question, or returns why it cannot. Without a provider
// the question goes to the model that the conversation uses.
func (c Client) askAside(ctx context.Context, a *asides, q usecase.Submit) string {
	switch {
	case q.Text == "":
		return "/btw <question>\n"
	case q.Thread == "":
		return "No conversation to ask about yet\n"
	}
	q.Key = newID()
	started := time.Now()
	a.start(ctx, func(ctx context.Context) string {
		r, err := c.API.Call(ctx, host.Request{Op: host.Ask, Submit: q}, host.Events{})
		if err == nil && r.Aside == nil {
			err = usecase.ErrChanged
		}
		return c.formatAside(q.Text, r.Aside, err, time.Since(started))
	})
	return ""
}

func (c Client) formatAside(question string, v *usecase.Aside, err error, took time.Duration) string {
	st := c.style()
	head := "\n" + st.boldCyan("? btw") + " " + st.dim(previewBusyText(question)) + "\n"
	if err != nil {
		if err.Error() == "unknown operation" {
			err = errors.New("the running hive server is too old for /btw; it is replaced once no turn is running")
		}
		return c.overSpinner(head + st.errorLine(err.Error()) + "\n\n")
	}
	who := v.Target
	if v.Usage.Model != "" {
		who.Model = v.Usage.Model
	}
	foot := "btw · " + shortTarget(target(who)) + " · " + turnElapsed(took)
	if n := v.Usage.Tokens; n != nil {
		foot += " · " + tokenCount(*n) + " tokens"
	}
	return c.overSpinner(head + strings.TrimRight(c.renderMarkdown(v.Text), "\n") + "\n" + st.dim(foot) + "\n\n")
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
