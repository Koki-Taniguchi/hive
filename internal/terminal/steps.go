package terminal

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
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

// stepDetail shows that work goes on while the step list stays the same.
func stepDetail(calls, agents int) string {
	var parts []string
	if agents > 0 {
		parts = append(parts, fmt.Sprintf("%d agent(s) running", agents))
	}
	if calls > 0 {
		parts = append(parts, fmt.Sprintf("%d call(s)", calls))
	}
	return strings.Join(parts, " · ")
}

func formatStepDockLine(st style, steps []activity.Step, detail string, width int) string {
	if len(steps) == 0 || width <= 0 {
		return ""
	}
	if detail != "" {
		detail = " · " + detail
		// Without room for both, the step matters more.
		if room := width - lineinput.VisibleWidth(detail); room >= 40 {
			return formatStepDockLine(st, steps, "", room) + st.dim(detail)
		}
	}
	done, total, active := activity.StepSummary(steps)
	head := fmt.Sprintf("📋 %d/%d", done, total)
	if st.on {
		head = st.cyan(head)
	}
	if active != "" {
		prefix := head + " " + st.boldCyan("▸") + " "
		avail := width - lineinput.VisibleWidth(prefix)
		if avail > 0 {
			return truncateANSI(prefix+st.bold(truncateCells(field(active), avail)), width)
		}
	}
	if done == total {
		return truncateANSI(head+" "+st.green("✓ all steps done"), width)
	}
	return truncateANSI(head, width)
}

func renderStepDelta(w io.Writer, st style, prev, next []activity.Step, width int) {
	if len(prev) == 0 {
		renderStepChecklist(w, st, next, width)
		return
	}
	done, total, _ := activity.StepSummary(next)
	prevByTitle := make(map[string]activity.StepStatus, len(prev))
	for _, s := range prev {
		prevByTitle[s.Title] = s.Status
	}
	limit := width - 14
	var printed bool
	for _, step := range next {
		if old, ok := prevByTitle[step.Title]; ok && old == step.Status {
			continue
		}
		title := truncateCells(field(step.Title), max(8, limit))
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
			continue
		}
		fmt.Fprintln(w, truncateANSI(fmt.Sprintf("%s %s %s %s", st.cyan("📋"), st.dim(fmt.Sprintf("(%d/%d)", done, total)), glyph, line), width))
		printed = true
	}
	if !printed && done == total && total > 0 {
		fmt.Fprintln(w, truncateANSI(fmt.Sprintf("%s %s %s", st.cyan("📋"), st.dim(fmt.Sprintf("(%d/%d)", done, total)), st.green("✓ all steps done")), width))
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
