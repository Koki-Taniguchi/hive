package terminal

import (
	"fmt"
	"io"
	"slices"
	"sync"

	"github.com/Koki-Taniguchi/hive/internal/activity"
)

type stepTracker struct {
	mu    sync.Mutex
	steps []activity.Step
}

func (s *stepTracker) set(steps []activity.Step) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.steps = slices.Clone(steps)
}

func (s *stepTracker) clear() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.steps = nil
}

func (s *stepTracker) snapshot() []activity.Step {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.steps)
}

func renderStepChecklist(w io.Writer, st style, steps []activity.Step, width int) {
	if len(steps) == 0 {
		return
	}
	done, total, _ := activity.StepSummary(steps)
	limit := width - 4
	header := fmt.Sprintf("Steps (%d/%d)", done, total)
	if st.on {
		header = st.cyan("📋") + " " + st.bold(header)
		fmt.Fprintln(w, truncateANSI(header, width))
	} else {
		fmt.Fprintf(w, "%s\n", header)
	}
	for _, step := range steps {
		title := truncateCells(field(step.Title), limit)
		var glyph, line string
		switch step.Status {
		case activity.StepDone:
			glyph = st.green("✓")
			line = st.dim(title)
		case activity.StepInProgress:
			glyph = st.boldCyan("▸")
			line = st.bold(title)
		case activity.StepFailed:
			glyph = st.red("✗")
			line = st.red(title)
		case activity.StepSkipped:
			glyph = st.dim("–")
			line = st.dim(title)
		default:
			glyph = st.dim("○")
			line = st.dim(title)
		}
		fmt.Fprintln(w, truncateANSI("  "+glyph+" "+line, width))
	}
}

func (c Client) handleSteps(tracker *stepTracker) {
	st := c.style()
	steps := tracker.snapshot()
	if len(steps) == 0 {
		fmt.Fprintln(c.Out, st.dim("No active steps yet (agents update progress automatically via update_steps)"))
		return
	}
	renderStepChecklist(c.Out, st, steps, c.width())
}
