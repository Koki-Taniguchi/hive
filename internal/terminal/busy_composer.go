package terminal

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/Koki-Taniguchi/hive/internal/lineinput"
)

// Terminals supporting synchronized output display the replacement as
// one frame. Others ignore this private mode and still receive normal VT.
const (
	syncStart = "\033[?2026h"
	syncEnd   = "\033[?2026l"
)

// The composer owns the transient rows below the transcript for one foreground
// turn. Its input buffer belongs to the editor and outlives this view.
type busyComposer struct {
	mu             sync.Mutex
	form           *lineinput.Pending
	keys           *lineinput.KeyDecoder
	out            io.Writer
	st             style
	width          func() int
	contextBar     func(int) string
	limits         func(int) string
	raw            func() (func(), error)
	restore        func()
	interrupt      chan struct{}
	queued         int
	preview        string
	dirty          bool
	status         string
	lastStatus     string
	stepLine       string
	unfinished     string
	workerLines    []string
	lines          []busyLine
	seq            int         // of the last entry in lines
	originals      []*original // rows that a translation may still replace
	stdout, stderr *busyOutput
}

// An original is reasoning in the transcript that a translation can replace.
type original struct {
	seq        int    // consecutive when nothing was printed in between
	sgr        string // empty for rows with their own header
	render     func(text string) string
	first, end int // transcript lines, once printed
}

// withComposer returns a copy. Approval and question callbacks continue to
// use the original streams while the composer is suspended.
func (c Client) withComposer(ed *lineinput.Editor) Client {
	return c.withComposerChrome(ed, nil, nil)
}

func (c Client) withComposerLimits(ed *lineinput.Editor, limits func(int) string) Client {
	return c.withComposerChrome(ed, nil, limits)
}

func (c Client) withComposerChrome(ed *lineinput.Editor, contextBar, limits func(int) string) Client {
	if ed == nil || !c.ANSI || ed.Raw == nil || c.HasInput == nil {
		return c
	}
	restore, err := ed.Raw()
	if err != nil {
		return c
	}
	b := &busyComposer{
		form: ed.BeginPending(c.composerPrompt(dialogue{}, statusSummary{activeRun: "busy"}), "Type a follow-up"),
		keys: ed.KeyDecoder(), out: c.Out, st: c.style(), width: c.width, contextBar: contextBar, limits: limits,
		raw: ed.Raw, restore: restore, interrupt: make(chan struct{}, 1),
	}
	b.draw()
	b.stdout = &busyOutput{panel: b, dst: c.Out}
	b.stderr = &busyOutput{panel: b, dst: c.Err}
	c.Out, c.Err = b.stdout, b.stderr
	return c
}

func (c Client) composer() *busyComposer {
	if w, ok := c.Err.(*busyOutput); ok {
		return w.panel
	}
	return nil
}

func (b *busyComposer) hasQueued() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.queued > 0
}

func (b *busyComposer) isRecalling() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.form.Recalling()
}

func (b *busyComposer) isTyping() bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.form.Typing()
}

func (b *busyComposer) syncQueueLocked(count int, preview string) {
	b.queued = count
	b.preview = preview
	b.dirty = true
}

func (b *busyComposer) setStatus(line string) {
	b.mu.Lock()
	b.status = line
	b.mu.Unlock()
}

func (b *busyComposer) setStepLine(line string) {
	b.mu.Lock()
	if b.stepLine != line {
		b.stepLine = line
		b.dirty = true
	}
	b.mu.Unlock()
}

// lineTail prepares the end of an unfinished line for display.
func lineTail(s string) string {
	const limit = 4096 // wider than any screen
	if cut := len(s) - limit; cut > 0 {
		for !utf8.RuneStart(s[cut]) {
			cut++
		}
		s = s[cut:]
	}
	return strings.ReplaceAll(Safe(s), "\t", "    ")
}

// setUnfinished shows the end of a reply line that has no newline yet.
func (b *busyComposer) setUnfinished(line string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	if b.unfinished != line {
		b.unfinished = line
		b.dirty = true
	}
	b.mu.Unlock()
}

func (b *busyComposer) setWorkerLines(lines []string) {
	b.mu.Lock()
	b.workerLines = lines
	b.dirty = true
	b.mu.Unlock()
}

func (b *busyComposer) draw() {
	width := b.width()
	hint := "Enter queue · Ctrl+C stop"
	if b.queued > 0 {
		hint = "↑ edit · Ctrl+C stop & send · Enter queue"
		if lineinput.VisibleWidth(hint) > width {
			hint = "↑ edit · Ctrl+C send"
		}
	}
	if b.form.Recalling() {
		hint = "Editing · Enter requeue · Esc discard"
	}
	footer := b.st.dim(truncateCells(hint, width))
	if b.queued > 0 {
		preview := fmt.Sprintf("↳ %d queued · %s", b.queued, b.preview)
		footer = b.st.cyan(truncateCells(preview, width)) + "\n" + footer
	}
	if b.limits != nil {
		footer = b.limits(width) + "\n" + footer
	}
	if b.contextBar != nil {
		if bar := b.contextBar(width); bar != "" {
			footer = bar + "\n" + footer
		}
	}
	if b.status != "" {
		footer = truncateANSI(b.status, width) + "\n" + footer
	}
	if b.stepLine != "" {
		footer = truncateANSI(b.stepLine, width) + "\n" + footer
	}
	if len(b.workerLines) > 0 {
		footer = strings.Join(b.workerLines, "\n") + "\n" + footer
	}
	b.lastStatus = b.status
	unfinished := b.unfinished
	if !b.st.on && b.stdout != nil {
		unfinished = lineTail(string(b.stdout.partial)) // unstyled text has no Markdown buffer
	}
	b.form.DrawUnder(b.out, width, b.st.dim(tailCells(unfinished, width)), footer)
}

func (b *busyComposer) suspend() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.seq++ // a dialog prints next
	if b.restore != nil {
		b.form.Clear(b.out, b.width())
		b.flush()
		for _, w := range []*busyOutput{b.stdout, b.stderr} {
			if len(w.partial) > 0 {
				fmt.Fprintln(w.dst, string(w.partial))
				w.partial = nil
			}
		}
		b.restore()
		b.restore = nil
	}
}

func (b *busyComposer) resume() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if restore, err := b.raw(); err == nil {
		b.restore = restore
		b.draw()
	}
}

// Run only while the polling loop owns stdin. Decode a burst as a batch so
// Enter immediately followed by Ctrl+C cannot lose the submitted message.
func (b *busyComposer) poll(ready func() bool, resize bool, q *busyQueue) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.restore == nil {
		return
	}
	redraw := resize || b.dirty || b.status != b.lastStatus || len(b.lines) > 0
	b.dirty = false
	if resize {
		b.form.Reflow(b.width())
	}
	for range 4096 {
		k, ok, _ := b.keys.Poll(ready)
		if !ok {
			break
		}
		if b.form.HandleEvent(k) {
			continue
		}
		redraw = true
		if k.Kind == lineinput.KeyUp && q.recall() {
			b.queued--
			b.preview = q.latest()
			continue
		}
		line, interrupt := b.form.Press(k)
		if interrupt {
			select {
			case b.interrupt <- struct{}{}:
			default:
			}
			break
		}
		if text := strings.TrimSpace(line); text != "" && !q.intercept(text) {
			b.queued = q.push(text)
			b.preview = q.latest()
		}
	}
	if redraw {
		if len(b.lines) > 0 {
			io.WriteString(b.out, syncStart)
			b.form.Clear(b.out, b.width())
			b.flush()
			b.draw()
			io.WriteString(b.out, syncEnd)
			return
		}
		b.draw()
	}
}

// busyOutput inserts completed lines above the form without letting the
// spinner, tool output and keystrokes overwrite one another.
type busyOutput struct {
	panel   *busyComposer
	dst     io.Writer
	partial []byte
}

type busyLine struct {
	dst  *busyOutput
	text []byte
	at   *original
}

func (b *busyComposer) flush() {
	for _, line := range b.lines {
		if line.at == nil {
			_, _ = line.dst.dst.Write(line.text)
			continue
		}
		screen := b.out.(*selectionWriter)
		line.at.first = screen.nextLine()
		_, _ = line.dst.dst.Write(line.text)
		line.at.end = screen.nextLine()
	}
	clear(b.lines)
	b.lines = b.lines[:0]
}

// show prints complete rows that replace can change later.
func (w *busyOutput) show(rows, sgr string, render func(string) string) *original {
	b := w.panel
	if _, ok := b.out.(*selectionWriter); !ok {
		_, _ = io.WriteString(w, rows)
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.restore == nil {
		_, _ = io.WriteString(w.dst, rows)
		return nil
	}
	b.seq++
	at := &original{seq: b.seq, sgr: sgr, render: render}
	b.originals = append(b.originals, at)
	b.lines = append(b.lines, busyLine{w, []byte(rows), at})
	return at
}

// waiting reports that replace will work soon.
func (b *busyComposer) waiting() bool {
	if b == nil {
		return false
	}
	w, ok := b.out.(*selectionWriter)
	return ok && w.waiting()
}

// replace puts a translation in the place of its original. It reports false
// when the original has left the screen or may have moved.
func (b *busyComposer) replace(p passage) bool {
	if b == nil || p.from == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.restore == nil {
		return false
	}
	io.WriteString(b.out, syncStart)
	b.form.Clear(b.out, b.width())
	b.flush()
	moved, ok := b.out.(*selectionWriter).replace(p.from.first, p.to.end, p.from.render(p.text))
	b.draw()
	io.WriteString(b.out, syncEnd)
	// Translations keep the order of the originals, so only later ones remain.
	for len(b.originals) > 0 && b.originals[0].seq <= p.to.seq {
		b.originals = b.originals[1:]
	}
	for _, at := range b.originals {
		at.first += moved
		at.end += moved
	}
	return ok
}

func isTerminalOSC(p []byte) bool {
	return bytes.HasPrefix(p, []byte("\033]0;")) ||
		bytes.HasPrefix(p, []byte("\033]9;")) ||
		bytes.HasPrefix(p, []byte("\033]7501;")) ||
		bytes.HasPrefix(p, []byte("\033]7577;"))
}

func (w *busyOutput) Write(p []byte) (int, error) {
	b := w.panel
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.restore == nil || isTerminalOSC(p) {
		return w.dst.Write(p)
	}
	// NO_COLOR and some summaries arrive as several writes per line.
	n := len(p)
	end := bytes.LastIndexByte(p, '\n') + 1
	if end > 0 {
		// Coalesce output from the same stream until the next input tick.
		i := len(b.lines) - 1
		if i < 0 || b.lines[i].dst != w || b.lines[i].at != nil {
			b.lines = append(b.lines, busyLine{dst: w})
			b.seq++
			i++
		}
		line := &b.lines[i]
		line.text = append(line.text, w.partial...)
		line.text = append(line.text, p[:end]...)
		w.partial = w.partial[:0]
	}
	w.partial = append(w.partial, p[end:]...)
	b.dirty = b.dirty || !b.st.on
	return n, nil
}
