package terminal

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Koki-Taniguchi/hive/internal/lineinput"
)

// Claude Code-inspired pulsing star/sparkle frames for thinking/reasoning.
var spinnerFrames = [...]string{"·", "✢", "✳", "✶", "✻", "✽", "✻", "✶", "✳", "✢"}

var thinkingVerbs = [...]string{
	"Thinking",
	"Reasoning",
	"Analyzing",
	"Brewing",
	"Working",
}

const defaultSpinnerInterval = 110 * time.Millisecond

// setWindowTitle updates the terminal tab/window title via OSC 0 when ANSI is
// enabled. All control characters are neutralized through field before writing.
func setWindowTitle(w io.Writer, ansi bool, state, label string) {
	if !ansi {
		return
	}
	title := "hive"
	if state != "" {
		title += " · " + field(state)
	}
	if label != "" {
		title += " · " + field(label)
	}
	fmt.Fprintf(w, "\033]0;%s\007", title)
}

// notifyTerminal sends a desktop notification via OSC 9 (supported by iTerm2,
// Ghostty, WezTerm, Kitty, and Windows Terminal; silently ignored elsewhere).
func notifyTerminal(w io.Writer, enabled bool, msg string) {
	if !enabled || msg == "" {
		return
	}
	fmt.Fprintf(w, "\033]9;%s\007", field(msg))
}

// spinner renders an animated reasoning/activity indicator on stderr while
// waiting for provider output, including elapsed time and streamed output
// estimates. Every method is nil-safe so non-ANSI runs do zero work.
type spinner struct {
	mu         sync.Mutex
	w          io.Writer
	st         style
	widthFn    func() int
	label      string
	detail     string
	thought    string
	thoughtBuf strings.Builder
	tokens     int
	started    time.Time
	frame      int
	tick       int
	paused     bool
	drawn      bool
	drawnWidth int
	stopped    bool
	quit       chan struct{}
	done       chan struct{}
}

func startSpinner(w io.Writer, st style, enabled bool, label string, interval time.Duration) *spinner {
	return startSpinnerWithWidth(w, st, enabled, label, interval, nil)
}

func startSpinnerWithWidth(w io.Writer, st style, enabled bool, label string, interval time.Duration, widthFn func() int) *spinner {
	if !enabled {
		return nil
	}
	if interval <= 0 {
		interval = defaultSpinnerInterval
	}
	s := &spinner{
		w:       w,
		st:      st,
		widthFn: widthFn,
		label:   label,
		started: time.Now(),
		quit:    make(chan struct{}),
		done:    make(chan struct{}),
	}
	s.mu.Lock()
	s.drawLocked()
	s.mu.Unlock()
	go s.loop(interval)
	return s
}

func (s *spinner) loop(interval time.Duration) {
	defer close(s.done)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-s.quit:
			return
		case <-ticker.C:
			s.mu.Lock()
			if !s.paused && !s.stopped {
				s.frame = (s.frame + 1) % len(spinnerFrames)
				s.tick++
				s.drawLocked()
			}
			s.mu.Unlock()
		}
	}
}

func (s *spinner) shimmer(text string) string {
	if !s.st.on {
		return text
	}
	runes := []rune(text)
	if len(runes) == 0 {
		return ""
	}
	spot := s.tick % (len(runes) + 4)
	var b strings.Builder
	for i, r := range runes {
		switch {
		case i == spot:
			b.WriteString("\033[1;33m")
			b.WriteRune(r)
			b.WriteString(ansiReset)
		case i == spot-1 || i == spot+1:
			b.WriteString("\033[33m")
			b.WriteRune(r)
			b.WriteString(ansiReset)
		default:
			b.WriteString("\033[38;5;173m")
			b.WriteRune(r)
			b.WriteString(ansiReset)
		}
	}
	return b.String()
}

func (s *spinner) maxLineWidth() int {
	return lineinput.TerminalWidth(s.widthFn) - 1
}

func (s *spinner) drawLocked() {
	elapsed := int(time.Since(s.started).Seconds())
	verb := field(s.label)
	if verb == "" {
		verb = thinkingVerbs[(elapsed/6)%len(thinkingVerbs)]
	}
	glyph := s.st.boldYellow(spinnerFrames[s.frame])
	meta := fmt.Sprintf("%ds", elapsed)
	if s.tokens > 0 {
		meta += fmt.Sprintf(" · ↓ %d tokens", s.tokens)
	}
	if s.detail != "" {
		meta += " · " + field(s.detail)
	}
	maxW := s.maxLineWidth()
	panel, inline := s.w.(*busyOutput)
	cancelHint := " · ctrl+c to cancel"
	if inline {
		cancelHint = ""
	}
	if s.thought != "" {
		base := fmt.Sprintf("%s %s (%s%s)", spinnerFrames[s.frame], verb+"…", meta, cancelHint)
		avail := maxW - lineinput.VisibleWidth(base) - 3
		if avail >= 6 {
			meta += " · " + truncateCells(field(s.thought), avail)
		}
	}
	line := fmt.Sprintf("%s %s %s", glyph, s.shimmer(verb+"…"), s.st.dim("("+meta+cancelHint+")"))
	line = truncateANSI(line, maxW)
	if inline {
		panel.panel.setStatus(line)
		s.drawn = true
		return
	}
	fmt.Fprint(s.w, s.erase(maxW+1), line)
	s.drawnWidth = lineinput.VisibleWidth(line)
	s.drawn = true
}

func (s *spinner) erase(cols int) string {
	if s.drawn && s.drawnWidth > cols {
		return fmt.Sprintf("\r\033[%dA\033[J", (s.drawnWidth-1)/cols)
	}
	return "\r\033[2K"
}

func (s *spinner) clearLocked() {
	if s.drawn {
		if w, ok := s.w.(*busyOutput); ok {
			w.panel.setStatus("")
		} else {
			fmt.Fprint(s.w, s.erase(s.maxLineWidth()+1))
		}
		s.drawn = false
	}
}

func (s *spinner) setDetail(detail string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.detail = detail
	if !s.paused && !s.stopped {
		s.drawLocked()
	}
	s.mu.Unlock()
}

// setPhase updates both the active status verb and optional detail text and
// resumes the spinner so the terminal never sits silent between phases.
func (s *spinner) setPhase(label, detail string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if !s.stopped {
		if label != "" {
			s.label = label
			if label != "Thinking" {
				s.thought = ""
				s.thoughtBuf.Reset()
			}
		}
		s.detail = detail
		s.paused = false
		s.drawLocked()
	}
	s.mu.Unlock()
}

// addThought streams a reasoning snippet into the active spinner line so the
// user can see what the model is currently thinking about in real time.
func (s *spinner) addThought(delta string) {
	if s == nil || delta == "" {
		return
	}
	s.mu.Lock()
	if !s.stopped {
		s.thoughtBuf.WriteString(delta)
		if s.thoughtBuf.Len() > 1024 {
			tail := s.thoughtBuf.String()
			cut := len(tail) - 512
			for cut < len(tail) && !utf8.RuneStart(tail[cut]) {
				cut++
			}
			s.thoughtBuf.Reset()
			s.thoughtBuf.WriteString(tail[cut:])
		}
		if snippet := latestThoughtSnippet(s.thoughtBuf.String(), 48); snippet != "" {
			s.label = "Thinking"
			s.thought = snippet
			s.paused = false
			s.drawLocked()
		}
	}
	s.mu.Unlock()
}

func latestThoughtSnippet(raw string, maxCells int) string {
	lines := strings.Split(Safe(raw), "\n")
	for _, line := range slices.Backward(lines) {
		line := strings.TrimSpace(line)
		line = strings.TrimLeft(line, "#>-* ")
		line = strings.ReplaceAll(line, "**", "")
		line = strings.ReplaceAll(line, "`", "")
		line = strings.Join(strings.Fields(line), " ")
		if line != "" {
			return truncateCells(line, maxCells)
		}
	}
	return ""
}

func (s *spinner) addOutputBytes(n int) {
	if s == nil || n <= 0 {
		return
	}
	s.mu.Lock()
	s.tokens += max(1, n/4)
	s.mu.Unlock()
}

func (s *spinner) pause() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.paused = true
	// The composer owns the status row. Keep its height stable while
	// inserting streamed text above it.
	if _, inline := s.w.(*busyOutput); !inline {
		s.clearLocked()
	}
	s.mu.Unlock()
}

func (s *spinner) resume(label string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if !s.stopped {
		if label != "" {
			s.label = label
		}
		s.paused = false
		s.drawLocked()
	}
	s.mu.Unlock()
}

func (s *spinner) stop() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	s.stopped = true
	close(s.quit)
	s.mu.Unlock()
	<-s.done
	s.mu.Lock()
	s.clearLocked()
	s.mu.Unlock()
}
