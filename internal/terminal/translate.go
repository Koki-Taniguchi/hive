package terminal

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

const (
	maxTranslations  = 3       // calls at once
	translationBatch = 600     // bytes that start a call before the reasoning ends
	maxTranslation   = 6 << 10 // bytes in one call
	secretWindow     = 4 << 10 // bytes checked together for secrets
	secretPieces     = 8       // pieces of one word to put together

	translationRetry = 100 * time.Millisecond
)

// A passage is a run of reasoning lines from one agent.
type passage struct {
	agent, text string
	paragraph   bool      // a blank line precedes it
	from, to    *original // its rows, when a translation can replace them
}

// follows reports whether one translation can cover both passages. On screen
// it replaces a single run of rows, without anything else in between.
func (p passage) follows(prev passage) bool {
	if p.from == nil || prev.to == nil {
		return p.agent == prev.agent && p.from == prev.to
	}
	return p.agent == prev.agent && p.from.sgr != "" && p.from.sgr == prev.to.sgr && p.from.seq == prev.to.seq+1
}

// translator translates reasoning during a turn. The original is already on
// screen, so nothing waits for it. Reasoning that arrives while every call is
// taken goes into the next one, and results keep the order of the originals.
type translator struct {
	lang   domain.Language
	call   func(context.Context, string) (string, error)
	notify func() // called without locks after each call
	ctx    context.Context
	cancel context.CancelFunc
	jobs   sync.WaitGroup

	mu       sync.Mutex
	recent   map[int][]string // the last lines of reasoning, by stream
	waiting  []passage
	size     int
	sent     int
	taken    int
	running  int
	done     map[int]passage // by call; without text after a failure
	failures int
	off      error
}

func newTranslator(ctx context.Context, lang domain.Language, call func(context.Context, string) (string, error), notify func()) *translator {
	ctx, cancel := context.WithCancel(ctx)
	return &translator{lang: lang, call: call, notify: notify, ctx: ctx, cancel: cancel, recent: map[int][]string{}, done: map[int]passage{}}
}

// add queues text unless it is already in the chosen language. Agents that
// run at once have separate streams, even with the same name.
func (t *translator) add(stream int, p passage) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	// The server checks each call, but a label and its value can end up in
	// different calls, or the label can already be in the chosen language.
	// Without line breaks, a header matches its value on the next line.
	lines := append(t.recent[stream], strings.ReplaceAll(p.text, "\n", " "))
	skip := t.off != nil || len(p.text) > maxTranslation || t.lang.Wrote(p.text) || secretAcross(lines)
	t.recent[stream] = lastBytes(lines, secretWindow)
	if skip {
		return
	}
	t.waiting = append(t.waiting, p)
	t.size += len(p.text)
	if t.size >= translationBatch {
		t.startLocked()
	}
}

// secretAcross checks the lines together. Other events can cut a line inside a
// word, so the last ones are also joined directly, from each possible start.
func secretAcross(lines []string) bool {
	last := len(lines) - 1
	before := strings.Join(lines[:last], " ")
	if domain.ContainsSecret(before+" "+lines[last]) || domain.ContainsSecret(before+lines[last]) {
		return true
	}
	for i := max(0, last-secretPieces+1); i < last; i++ {
		if domain.ContainsSecret(strings.Join(lines[i:], "")) {
			return true
		}
	}
	return false
}

// lastBytes keeps the end of lines, counting a separator after each one.
func lastBytes(lines []string, limit int) []string {
	extra := len(strings.Join(lines, " ")) - limit
	for extra > len(lines[0]) {
		extra -= len(lines[0]) + 1
		lines = lines[1:]
	}
	lines[0] = lines[0][max(0, extra):]
	return lines
}

// flush starts on what is queued, at the end of a block of reasoning.
func (t *translator) flush() {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.startLocked()
}

func (t *translator) startLocked() {
	for len(t.waiting) > 0 && t.running < maxTranslations && t.off == nil && t.ctx.Err() == nil {
		job := t.waiting[0]
		n := 1
		for ; n < len(t.waiting) && t.waiting[n].follows(t.waiting[n-1]); n++ {
			sep := "\n"
			if t.waiting[n].paragraph {
				sep = "\n\n"
			}
			if len(job.text)+len(sep)+len(t.waiting[n].text) > maxTranslation {
				break
			}
			job.text += sep + t.waiting[n].text
			job.to = t.waiting[n].to
		}
		for _, p := range t.waiting[:n] {
			t.size -= len(p.text)
		}
		t.waiting = t.waiting[n:]
		id := t.sent
		t.sent++
		t.running++
		t.jobs.Go(func() { t.run(id, job) })
	}
}

func (t *translator) run(id int, job passage) {
	text, err := t.call(t.ctx, job.text)
	if t.ctx.Err() != nil {
		return
	}
	t.mu.Lock()
	if t.off != nil {
		t.mu.Unlock()
		return
	}
	t.running--
	if err == nil {
		t.failures = 0
	} else if t.failures++; t.failures == 2 || errors.Is(err, errOldServer) {
		// The original stays readable, so do not keep paying for failures.
		t.off, t.waiting, t.size = err, nil, 0
		t.cancel()
	}
	t.done[id] = passage{agent: job.agent, text: text, from: job.from, to: job.to}
	t.startLocked()
	t.mu.Unlock()
	t.notify()
}

// take returns the finished translations that follow the last ones taken.
func (t *translator) take() []passage {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []passage
	for ; ; t.taken++ {
		p, ok := t.done[t.taken]
		if !ok {
			return out
		}
		delete(t.done, t.taken)
		if strings.TrimSpace(p.text) != "" {
			out = append(out, p)
		}
	}
}

// problem reports once why translation stopped for this turn.
func (t *translator) problem() error {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.off == nil || t.off == errReported {
		return nil
	}
	err := t.off
	t.off = errReported
	return err
}

func (t *translator) stop() {
	if t != nil {
		t.cancel()
	}
}

// wait returns once the stopped calls have released their resources.
func (t *translator) wait() {
	if t != nil {
		t.cancel()
		t.jobs.Wait()
	}
}

// finished reports that nothing more will come after take.
func (t *translator) finished() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.off != nil || t.running == 0 && len(t.waiting) == 0 && len(t.done) == 0
}

// lateTranslations continue after their turn. They only take the place of the
// original, because anything printed below the reply would split the session.
type lateTranslations struct {
	mu      sync.Mutex
	from    []*translator
	changed chan struct{}
}

func (l *lateTranslations) add(t *translator) {
	l.mu.Lock()
	l.from = append(l.from, t)
	l.mu.Unlock()
	l.signal()
}

func (l *lateTranslations) signal() {
	if l == nil {
		return
	}
	select {
	case l.changed <- struct{}{}:
	default:
	}
}

func (l *lateTranslations) empty() bool {
	if l == nil {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.from) == 0
}

func (l *lateTranslations) take() (out []passage) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.from = slices.DeleteFunc(l.from, func(t *translator) bool {
		out = append(out, t.take()...)
		if !t.finished() {
			return false
		}
		t.stop()
		return true
	})
	return out
}

func (l *lateTranslations) stop() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, t := range l.from {
		t.wait()
	}
	l.from = nil
}

// above is for the input box between turns, which it leaves cleared.
func (l *lateTranslations) above(w *selectionWriter) func() {
	if l.empty() {
		return nil
	}
	if w.waiting() {
		time.AfterFunc(translationRetry, l.signal)
		return nil
	}
	ready := l.take()
	if len(ready) == 0 {
		return nil
	}
	return func() {
		for _, p := range ready {
			w.translate(p)
		}
	}
}

var (
	errReported  = errors.New("reported")
	errOldServer = errors.New("the running hive server is too old to translate; it is replaced once no turn is running")
)

// CanTranslate checks that the server behind api knows about translation. An
// older one rejects the whole settings file over the unknown language field.
func CanTranslate(ctx context.Context, api host.Executor) error {
	english, _ := domain.LanguageByCode("en")
	_, err := Client{API: api}.translate("", "", english)(ctx, "")
	if err != nil && err.Error() == usecase.ErrTranslateBlank.Error() {
		return nil
	}
	return err
}

// translate asks the server, which picks the light model.
func (c Client) translate(thread, project string, lang domain.Language) func(context.Context, string) (string, error) {
	return func(ctx context.Context, text string) (string, error) {
		r, err := c.API.Call(ctx, host.Request{Op: host.Translate, Thread: thread, Project: project, Language: lang.Code, Value: &text}, host.Events{})
		switch {
		case err != nil && err.Error() == "unknown operation":
			return "", errOldServer
		case err != nil:
			return "", err
		case r.Translation == nil:
			return "", usecase.ErrChanged
		}
		return r.Translation.Text, nil
	}
}

// lockEvents keeps the events of a turn apart from finished translations.
func lockEvents(h host.Events, mu sync.Locker) host.Events {
	if f := h.Activity; f != nil {
		h.Activity = func(e activity.Event) { mu.Lock(); defer mu.Unlock(); f(e) }
	}
	if f := h.Started; f != nil {
		h.Started = func(thread, key string) { mu.Lock(); defer mu.Unlock(); f(thread, key) }
	}
	if f := h.Goal; f != nil {
		h.Goal = func(notice, reason string, revision uint64) {
			mu.Lock()
			defer mu.Unlock()
			f(notice, reason, revision)
		}
	}
	for _, f := range []*func(string){&h.Text, &h.Thinking, &h.Narration} {
		if write := *f; write != nil {
			*f = func(s string) { mu.Lock(); defer mu.Unlock(); write(s) }
		}
	}
	if f := h.Confirm; f != nil {
		h.Confirm = func(ctx context.Context, a agent.Approval) agent.Decision {
			mu.Lock()
			defer mu.Unlock()
			return f(ctx, a)
		}
	}
	if f := h.Input; f != nil {
		h.Input = func(ctx context.Context, q agent.Question) []string { mu.Lock(); defer mu.Unlock(); return f(ctx, q) }
	}
	return h
}
