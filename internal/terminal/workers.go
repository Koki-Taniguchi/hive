package terminal

import (
	"cmp"
	"fmt"
	"strings"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
)

type workerState struct {
	id         int
	index      int
	label      string
	state      activity.State
	detail     string
	started    time.Time
	ended      time.Time
	merged     bool
	conflict   bool
	cleaned    bool
	outOfScope bool
	worktree   bool
}

// workerTracker tracks delegated children during one turn to render the live
// parallel Workers dock, assign distinct color tags to concurrent workers,
// and produce a concise post-turn summary.
type workerTracker struct {
	order          []int
	byID           map[int]*workerState
	now            func() time.Time
	extraMerged    int
	extraConflicts int
}

func newWorkerTracker(now func() time.Time) *workerTracker {
	if now == nil {
		now = time.Now
	}
	return &workerTracker{
		byID: map[int]*workerState{},
		now:  now,
	}
}

func (t *workerTracker) ensure(num int, input string) *workerState {
	if w, ok := t.byID[num]; ok {
		if label := parseWorkerLabel(input); label != "" && (w.label == "" || strings.HasPrefix(input, "[")) {
			w.label = label
		}
		return w
	}
	w := &workerState{
		id:      num,
		index:   len(t.order) + 1,
		label:   parseWorkerLabel(input),
		state:   activity.Running,
		started: t.now(),
	}
	if w.label == "" {
		w.label = fmt.Sprintf("worker-%d", w.index)
	}
	t.order = append(t.order, num)
	t.byID[num] = w
	return w
}

func (t *workerTracker) observe(e activity.Event) {
	if t == nil {
		return
	}
	switch {
	case e.Tool == "merge_agent":
		if w, ok := t.byID[e.Parent]; ok {
			if e.Item.State == activity.Failed {
				w.conflict = true
				w.detail = e.Output
			} else {
				w.merged = true
				w.cleaned = strings.Contains(e.Output, "cleaned")
				w.detail = e.Output
			}
			return
		}
		if e.Item.State == activity.Failed {
			t.extraConflicts++
		} else if e.Item.State == activity.Completed {
			t.extraMerged++
		}
	case e.Item.Kind == activity.Delegate:
		w := t.ensure(e.Item.Number, e.Input)
		if e.Tool == "delegate_fallback" && e.Delta {
			w.state = activity.Running
			w.detail = "fallback " + field(e.Output)
			return
		}
		w.state = e.Item.State
		if e.Item.State != activity.Running {
			w.ended = t.now()
			if e.Output != "" {
				w.detail = field(e.Output)
				if strings.Contains(e.Output, "out of scope") {
					w.outOfScope = true
				}
				if strings.Contains(e.Output, "file") {
					w.worktree = true
				}
			}
		}
	case e.Parent != 0:
		w, ok := t.byID[e.Parent]
		if !ok {
			return
		}
		if e.Reconnecting() {
			w.detail = field(e.Output)
			return
		}
		if e.Tool == "thinking" && e.Delta {
			if e.Output != "" {
				w.detail = field(e.Output)
			}
			return
		}
		if e.Item.State == activity.Running {
			w.detail = formatWorkerTool(e)
		}
	}
}

func (t *workerTracker) activeCount() int {
	if t == nil {
		return 0
	}
	n := 0
	for _, id := range t.order {
		if t.byID[id].state == activity.Running {
			n++
		}
	}
	return n
}

func (t *workerTracker) multiWorker() bool {
	return t != nil && len(t.order) >= 2
}

// tagFor returns a colorized "#N" badge when multiple workers are tracked in
// the same turn so parallel workers sharing a model stay distinguishable.
func (t *workerTracker) tagFor(st style, parentNum int) string {
	if !t.multiWorker() || parentNum == 0 {
		return ""
	}
	w, ok := t.byID[parentNum]
	if !ok {
		return ""
	}
	return workerColor(st, w.index)(fmt.Sprintf("#%d", w.index))
}

func workerColor(st style, index int) func(string) string {
	if !st.on {
		return func(s string) string { return s }
	}
	switch (index - 1) % 5 {
	case 0:
		return st.cyan
	case 1:
		return st.magenta
	case 2:
		return st.green
	case 3:
		return st.yellow
	default:
		return st.blue
	}
}

func parseWorkerLabel(input string) string {
	s := strings.TrimSpace(input)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "[") {
		if inside, _, ok := strings.Cut(s[1:], "]"); ok && strings.TrimSpace(inside) != "" {
			return field(strings.TrimSpace(inside))
		}
	}
	head, _, _ := strings.Cut(s, " · ")
	head, _, _ = strings.Cut(head, " [")
	return field(strings.TrimSpace(head))
}

func formatWorkerTool(e activity.Event) string { return toolSummary(e, 24) }

func toolName(e activity.Event) string {
	if e.Tool != "" {
		return field(toolLabel(e.Tool))
	}
	return cmp.Or(kindNames[e.Item.Kind], "Working")
}

// toolSummary names a call with at most limit cells of its input.
func toolSummary(e activity.Event, limit int) string {
	arg := strings.TrimSpace(field(e.Input))
	if arg == "" {
		return toolName(e)
	}
	return toolName(e) + "(" + truncateCells(arg, limit) + ")"
}

// dockLines renders a compact live board of delegated workers for busyComposer.
func (t *workerTracker) dockLines(st style, width int) []string {
	if t == nil || len(t.order) == 0 || width <= 0 {
		return nil
	}
	const maxRows = 6
	now := t.now()
	limit := min(len(t.order), maxRows)
	lines := make([]string, 0, limit+1)
	for _, id := range t.order[:limit] {
		w := t.byID[id]
		tag := workerColor(st, w.index)(fmt.Sprintf("#%d", w.index))
		label := truncateCells(w.label, 22)
		var glyph, status string
		switch {
		case w.conflict:
			glyph = st.red("✗")
			status = st.red("conflict")
		case w.merged:
			glyph = st.green("✓")
			status = st.green("merged")
		case w.state == activity.Running:
			glyph = st.cyan("●")
			elapsed := max(0, int(now.Sub(w.started).Seconds()))
			status = st.dim(fmt.Sprintf("%ds", elapsed))
		case w.state == activity.Completed:
			glyph = st.green("✓")
			status = st.green("done")
		case w.state == activity.Interrupted:
			glyph = st.yellow("⊘")
			status = st.yellow("stopped")
		default:
			glyph = st.red("✗")
			status = st.red("failed")
		}
		if w.outOfScope {
			status += " " + st.yellow("⚠ scope")
		}
		prefix := fmt.Sprintf(" %s %s  %s %s", tag, st.bold(label), glyph, status)
		if w.detail != "" {
			avail := width - lineinput.VisibleWidth(prefix) - 3
			if avail >= 8 {
				prefix += st.dim(" · " + truncateCells(w.detail, avail))
			}
		}
		lines = append(lines, truncateANSI(prefix, width))
	}
	if extra := len(t.order) - limit; extra > 0 {
		lines = append(lines, st.dim(fmt.Sprintf(" … +%d more workers", extra)))
	}
	return lines
}

// summaryNote formats a compact post-turn summary of parallel workers and merges.
func (t *workerTracker) summaryNote() string {
	if t == nil {
		return ""
	}
	total := len(t.order)
	merged := t.extraMerged
	conflicts := t.extraConflicts
	done, failed, kept := 0, 0, 0
	for _, id := range t.order {
		w := t.byID[id]
		if w.state == activity.Completed {
			done++
		} else if w.state == activity.Failed {
			failed++
		}
		if w.merged {
			merged++
			if !w.cleaned {
				kept++
			}
		} else if w.conflict {
			conflicts++
			kept++
		} else if w.worktree {
			kept++
		}
	}
	if total == 0 && merged == 0 && conflicts == 0 {
		return ""
	}
	var parts []string
	if total == 1 {
		parts = append(parts, "1 worker")
	} else if total > 1 {
		parts = append(parts, fmt.Sprintf("%d workers", total))
	}
	var sub []string
	if total > 0 && failed > 0 {
		sub = append(sub, fmt.Sprintf("%d done", done), fmt.Sprintf("%d failed", failed))
	}
	if merged > 0 {
		sub = append(sub, fmt.Sprintf("%d merged", merged))
	}
	if conflicts > 0 {
		sub = append(sub, fmt.Sprintf("%d conflict", conflicts))
	}
	if kept > 0 {
		wtLabel := "1 worktree kept"
		if kept > 1 {
			wtLabel = fmt.Sprintf("%d worktrees kept", kept)
		}
		sub = append(sub, wtLabel+" · hive worktree prune")
	}
	if len(sub) > 0 {
		if len(parts) > 0 {
			return fmt.Sprintf("%s (%s)", parts[0], strings.Join(sub, " · "))
		}
		return strings.Join(sub, " · ")
	}
	return parts[0]
}
