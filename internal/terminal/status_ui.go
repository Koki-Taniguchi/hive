package terminal

import (
	"fmt"
	"io"
	"sync"
	"time"
)

var spinnerFrames = [...]string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

const defaultSpinnerInterval = 100 * time.Millisecond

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

// spinner renders a single-line animated status on stderr while waiting for
// provider output. Every method is nil-safe so non-ANSI runs do zero work.
type spinner struct {
	mu      sync.Mutex
	w       io.Writer
	st      style
	label   string
	started time.Time
	frame   int
	paused  bool
	drawn   bool
	stopped bool
	quit    chan struct{}
	done    chan struct{}
}

func startSpinner(w io.Writer, st style, enabled bool, label string, interval time.Duration) *spinner {
	if !enabled {
		return nil
	}
	if interval <= 0 {
		interval = defaultSpinnerInterval
	}
	s := &spinner{
		w:       w,
		st:      st,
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
				s.drawLocked()
			}
			s.mu.Unlock()
		}
	}
}

func (s *spinner) drawLocked() {
	elapsed := int(time.Since(s.started).Seconds())
	fmt.Fprintf(s.w, "\r\033[2K%s %s %s", s.st.cyan(spinnerFrames[s.frame]), s.st.dim(field(s.label)), s.st.dim(fmt.Sprintf("(%ds)", elapsed)))
	s.drawn = true
}

func (s *spinner) clearLocked() {
	if s.drawn {
		fmt.Fprint(s.w, "\r\033[2K")
		s.drawn = false
	}
}

func (s *spinner) pause() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.paused = true
	s.clearLocked()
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
