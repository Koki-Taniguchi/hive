package lineinput

import (
	"context"
	"io"
	"unicode/utf8"
)

// Pending edits a follow-up while a turn owns the foreground. Its state stays
// with the editor so returning to idle retains the cursor and pasted blocks.
// The caller serializes input and redraws with the turn's output.
type Pending struct {
	editor  Editor
	st      *editState
	cleared bool
}

func (e *Editor) BeginPending(prompt, placeholder string) *Pending {
	if e.pending == nil {
		e.pending = &editState{}
	}
	st := e.pending
	st.prompt, st.placeholder = prompt, placeholder
	st.shellPrompt = "" // commands wait for the end of the turn
	st.ansi, st.chrome, st.histIdx = e.ANSI, e.Chrome, len(e.history)
	// No callbacks into the running turn's mutable settings or workspace.
	return &Pending{editor: Editor{history: e.history, OnEvent: e.OnEvent, IsFile: e.IsFile}, st: st}
}

// BeginCard returns a view that takes the place of the input. It has a title
// instead of a prompt and receives no keys.
func (e *Editor) BeginCard() *Pending {
	return &Pending{st: &editState{ansi: e.ANSI, chrome: e.Chrome}}
}

// SetTitle also needs plain text apart from the styled prompt, because only
// the measured input can break between wide characters.
func (p *Pending) SetTitle(prompt, text string) {
	p.st.prompt, p.st.buf = prompt, []rune(text)
	p.st.cursor = len(p.st.buf)
}

func (p *Pending) HandleEvent(k Key) bool {
	return !p.st.pasting && p.editor.OnEvent != nil && p.editor.OnEvent(k)
}

// Recall edits a queued message independently of the user's current draft.
// The caller removes the message from the queue only if this succeeds.
func (p *Pending) Recall(message string) bool {
	st := p.st
	if st.savedDraft != nil || st.pasting || st.histSearch || len(st.popup.Items) != 0 {
		return false
	}
	saved := *st
	saved.cursorRow, saved.width = 0, 0
	saved.frame = editFrame{}
	st.swapDraft(editState{savedDraft: &saved, histIdx: len(p.editor.history), queuedImages: st.queuedImages + imageLabels(st.expandPastes())})
	st.setText(message)
	return true
}

// OnFirstRow reports whether the cursor has no displayed row above it.
func (p *Pending) OnFirstRow() bool {
	probe := *p.st
	return !probe.moveRow(-1)
}

func (p *Pending) Recalling() bool { return p.st.savedDraft != nil }

// Typing reports an unsent draft or a search, whose next keys can still arrive.
func (p *Pending) Typing() bool { return p.st.pasting || p.st.histSearch || len(p.st.buf) > 0 }

// Pasting reports a paste whose end is still to come.
func (p *Pending) Pasting() bool { return p.st.pasting }

// HasDraft reports text that the next prompt starts with.
func (e *Editor) HasDraft() bool { return e.pending != nil && len(e.pending.buf) > 0 }

func (st *editState) swapDraft(next editState) {
	next.prompt, next.shellPrompt, next.placeholder = st.prompt, st.shellPrompt, st.placeholder
	next.ansi, next.chrome = st.ansi, st.chrome
	next.width, next.cursorRow, next.header, next.footer = st.width, st.cursorRow, st.header, st.footer
	next.frame = st.frame
	*st = next
}

// Press returns a submitted message or an interrupt, never the draft on
// interrupt. Bracketed paste content cannot trigger either operation.
func (p *Pending) Press(k Key) (message string, interrupt bool) {
	st := p.st
	if k.Kind == KeyCtrlC && !st.pasting {
		st.histSearch, st.histQuery, st.popup = false, nil, Popup{}
		return "", true
	}
	if p.editor.applyKey(st, k) != editSubmit {
		return "", false
	}
	message = st.expandPastes()
	next := editState{histIdx: len(p.editor.history)}
	if st.savedDraft != nil {
		next = *st.savedDraft
	}
	next.queuedImages = st.queuedImages + imageLabels(message)
	st.swapDraft(next)
	return message, false
}

// Reflow measures the previous frame before editing the next one.
func (p *Pending) Reflow(width int) {
	if p.st.width > 0 && p.st.width != width {
		p.st.cursorRow = p.st.cursorRowAtWidth(width)
	}
	p.st.width = width
}

func (p *Pending) Draw(w io.Writer, width int, footer string) {
	p.DrawUnder(w, width, "", footer)
}

// DrawUnder also shows a row above the input. The caller fits it to the width.
func (p *Pending) DrawUnder(w io.Writer, width int, header, footer string) {
	p.Reflow(width)
	p.st.header, p.st.footer = header, footer
	p.st.renderFrame(w, p.cleared)
	p.cleared = false
}

func (p *Pending) Clear(w io.Writer, width int) {
	p.Reflow(width)
	p.st.clear(w)
	// The transcript only appends complete lines between Clear and Draw.
	// Everything below them has already been erased in this frame.
	p.cleared = true
	p.st.width = 0
}

// Poll reads at most one complete key without leaving a blocking reader
// behind when a turn finishes or an approval takes over stdin. Partial
// UTF-8 and VT sequences stay in the shared buffer for the next poll.
func (d *KeyDecoder) Poll(ready func() bool) (Key, bool, error) {
	for {
		n := d.r.Buffered()
		if n > 0 {
			data, _ := d.r.Peek(n)
			// A lone Escape gets one polling interval for a split VT
			// sequence. Never swallow the next key when it stands alone.
			if data[0] == 0x1b && (n == 1 && !d.r.pasting && d.escapePending && !ready() || n > 1 && !escapePrefix(data[1])) {
				d.escapePending = false
				_, _ = d.r.Discard(1)
				return Key{Kind: KeyEscape}, true, nil
			}
			if completeKey(data) {
				d.escapePending = false
				k, err := d.Next(context.Background())
				return k, err == nil, err
			}
		}
		if d.r.waiting != nil || !ready() {
			d.escapePending = n == 1
			return Key{}, false, nil
		}
		if _, err := d.r.Peek(n + 1); err != nil {
			return Key{}, false, err
		}
	}
}

func escapePrefix(b byte) bool {
	switch b {
	case '[', 'O', 'b', 'B', 'f', 'F', '\r', '\n':
		return true
	}
	return false
}

// wholeKey also accepts a lone Escape, which Next does not hold back, except
// in a paste, where it can be the start of the end.
func (in *input) wholeKey(b []byte) bool {
	return completeKey(b) || len(b) == 1 && b[0] == 0x1b && !in.pasting
}

func completeKey(b []byte) bool {
	if b[0] != 0x1b {
		return utf8.FullRune(b)
	}
	if len(b) == 1 {
		return false
	}
	switch b[1] {
	case 'O':
		return len(b) >= 3
	case '[':
		for _, c := range b[2:] {
			if c >= 0x40 && c <= 0x7e {
				return true
			}
		}
		return len(b) >= 34
	}
	return true
}
