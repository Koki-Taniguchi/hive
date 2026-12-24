package terminal

import (
	"fmt"
	"io"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/testprop"
)

// setHeight resizes like Ghostty does while the cursor is above the last row.
func (s *testTerminal) setHeight(rows int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for len(s.cells) < rows {
		s.cells = append(s.cells, make([]string, s.cols))
	}
	for len(s.cells) > rows {
		if last := len(s.cells) - 1; s.y < last && strings.Join(s.cells[last], "") == "" {
			s.cells = s.cells[:last]
			continue
		}
		s.cells = s.cells[1:]
		s.y--
	}
}

// The input box stays on the last row, below the end of the transcript,
// whatever heights the window goes through.
func TestHeightChangesLeaveNoEmptyRowsProperty(t *testing.T) {
	testprop.Config{Cases: 300, Seed: 7}.Check(t, func(seed int64) bool {
		r := rand.New(rand.NewSource(seed))
		term := newTestTerminal(24, 10+r.Intn(20))
		_, c, selection := composerOn(term)
		panel := c.composer()
		var want []string
		say := func(n int) {
			for range n {
				line := fmt.Sprintf("%d %s", len(want), strings.Repeat("推論", r.Intn(12)))
				fmt.Fprintf(c.Out, "\033[31m%s\033[0m\n", line)
				for _, row := range wrapSelection(nil, line, term.cols) {
					want = append(want, strings.TrimRight(row.text, " "))
				}
			}
		}
		say(40)
		panel.tick()
		term.answer(selection)
		for range 12 {
			for range 1 + r.Intn(3) { // the last of several changes counts
				term.setHeight(9 + r.Intn(26))
			}
			panel.poll(func() bool { return false }, true, nil)
			if r.Intn(3) == 0 {
				say(r.Intn(4)) // before the terminal replies
				panel.tick()
			}
			term.answer(selection)
			got := term.screen()
			form := slices.IndexFunc(got, func(row string) bool { return strings.HasPrefix(row, "───") })
			if form < 0 || got[len(got)-1] == "" || !slices.Equal(got[:form], want[len(want)-form:]) {
				t.Logf("seed %d height %d\n%s", seed, len(got), strings.Join(got, "\n"))
				return false
			}
		}
		return true
	})
}

func TestHeightChangeWhileIdle(t *testing.T) {
	term := newTestTerminal(24, 8)
	c, selection := recordedOn(term)
	selection.height = func() int {
		term.mu.Lock()
		defer term.mu.Unlock()
		return len(term.cells)
	}
	for i := range 20 {
		fmt.Fprintln(c.Out, i)
	}
	resize := make(chan struct{})
	in, keys := io.Pipe()
	ed := &lineinput.Editor{Reader: lineinput.New(in, io.Discard), Raw: selection.enable, Out: c.Out, Width: c.Width, ANSI: true, Chrome: true, Resize: resize}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = ed.Edit(t.Context(), "> ")
	}()
	settle := func(top string) {
		t.Helper()
		resize <- struct{}{}
		var got []string
		for range 1000 {
			term.answer(selection)
			if got = term.screen(); got[0] == top && strings.HasPrefix(got[len(got)-1], "───") {
				return
			}
			time.Sleep(time.Millisecond)
		}
		t.Errorf("%q", got)
	}
	settle("15")
	term.setHeight(12)
	settle("11")
	term.setHeight(9)
	term.setHeight(12) // the size is the same again
	settle("11")
	keys.Close()
	<-done
}
