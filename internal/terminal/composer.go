package terminal

import (
	"cmp"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

type statusSummary struct {
	branch     string // recorded for the thread's own worktree
	gitBranch  string // checked out in the current directory
	used       int64
	capacity   int64
	hasCtx     bool
	activeRun  string
	canSteer   bool
	waiting    int
	persistent bool
	shell      bool // a "!" command is in the input box
	stepsDone  int
	stepsTotal int
	showLimits bool
	limits     map[string]usecase.Observation
}

// lookupBranch runs git, so call it once per prompt and turn, never from a
// redraw.
func (c Client) lookupBranch(d dialogue, info *statusSummary) {
	info.gitBranch = ""
	if wd := d.workDir(); info.branch == "" && c.Branch != nil && wd != "" {
		info.gitBranch = c.Branch(wd)
	}
}

func (s *statusSummary) resetThread() {
	s.branch = ""
	s.used = 0
	s.capacity = 0
	s.hasCtx = false
	s.activeRun = ""
	s.canSteer = false
	s.waiting = 0
}

func (s *statusSummary) observeTurn(t domain.Turn) {
	u := t.Reply.Usage
	if u.Context != nil && u.Capacity != nil && *u.Capacity > 0 {
		s.used = *u.Context
		s.capacity = *u.Capacity
		s.hasCtx = true
	}
	s.activeRun = ""
	s.canSteer = false
	s.observeTurnLimit(t)
}

func (s *statusSummary) observeThread(t domain.Thread) {
	if t.Workspace.Branch != "" {
		s.branch = t.Workspace.Branch
	}
	s.activeRun = t.Active
}

func (s *statusSummary) observeStatus(v *usecase.ThreadStatus) {
	if v == nil {
		return
	}
	s.observeThread(v.Thread)
	s.canSteer = v.CanSteer
	s.waiting = v.Waiting
}

func (c Client) composerPrompt(d dialogue, info statusSummary) string {
	st := c.style()
	if !st.on {
		return "> "
	}
	if info.activeRun != "" {
		return st.boldCyan("> ")
	}
	if d.access.dangerous {
		return st.boldRed("> ")
	}
	if d.access.plan {
		return st.boldYellow("> ")
	}
	if d.access.current() == policy.Auto {
		return st.green("> ")
	}
	return st.boldCyan("> ")
}

// cycleMode advances the active permission/plan mode on Shift+Tab:
// default -> (auto if supported) -> dangerous -> (plan if supported) -> default.
func (c Client) cycleMode(d *dialogue) {
	p := &d.access
	canAuto := policy.Auto.Validate(d.provider) == nil
	canPlan := c.supportsPlan(d.provider)

	switch {
	case p.plan:
		p.plan = false
		p.auto = false
		p.dangerous = false
		p.next = policy.Default
	case p.dangerous:
		p.dangerous = false
		p.auto = false
		if canPlan {
			p.plan = true
			p.next = ""
		} else {
			p.next = policy.Default
		}
	case p.current() == policy.Auto:
		p.plan = false
		p.auto = false
		p.dangerous = true
		p.next = policy.Bypass
	default:
		p.plan = false
		if canAuto {
			p.dangerous = false
			p.auto = true
			p.next = policy.Auto
		} else if policy.Bypass.Validate(d.provider) == nil {
			p.auto = false
			p.dangerous = true
			p.next = policy.Bypass
		} else {
			p.auto = false
			p.plan = canPlan
			p.next = ""
		}
	}
}

func (c Client) composerFooter(d dialogue, info statusSummary, orch orchestratorState, drafts int, width int) string {
	return c.composerFooterAt(d, info, orch, drafts, width, c.currentTime())
}

func (c Client) composerFooterAt(d dialogue, info statusSummary, orch orchestratorState, drafts int, width int, now time.Time) string {
	st := c.style()
	var line1 []string

	// Orchestration picks the target per turn, so the last pick (already in
	// the turn summary) is not repeated; a pinned target is shown instead.
	if orch.enabled {
		badge := "✦ orch"
		if orch.lastRole != "" {
			badge += ":" + orch.lastRole
		}
		line1 = append(line1, st.boldCyan(badge))
	} else {
		prov := d.provider
		if d.model != "" {
			prov += "/" + d.model
		}
		line1 = append(line1, st.provider(field(shortTarget(prov))))
	}
	if d.effort != "" {
		line1 = append(line1, st.dim("effort:"+string(d.effort)))
	}

	if d.dir != "" {
		line1 = append(line1, st.dim(field(path.Base(d.dir))))
	}
	if branch := cmp.Or(info.branch, info.gitBranch); branch != "" {
		line1 = append(line1, st.dim("⎇ "+field(branch)))
	}
	if d.id != "" {
		line1 = append(line1, st.dim(field(strings.Replace(d.label(), d.id, shortID(d.id), 1))))
	} else if d.worktree {
		line1 = append(line1, st.cyan("worktree"))
	} else if d.scratch {
		line1 = append(line1, st.cyan("scratch"))
	}
	if info.hasCtx && info.capacity > 0 {
		pct := float64(info.used) * 100 / float64(info.capacity)
		ctxText := fmt.Sprintf("ctx %.0f%%", min(100, max(0, pct)))
		switch {
		case pct >= 85:
			line1 = append(line1, st.red(ctxText+" (/compact)"))
		case pct >= 65:
			line1 = append(line1, st.yellow(ctxText))
		default:
			line1 = append(line1, st.dim(ctxText))
		}
	}
	if d.share {
		line1 = append(line1, st.green("+memory"))
	}
	if d.global {
		line1 = append(line1, st.green("+global"))
	}
	if !d.shells.Empty() {
		line1 = append(line1, st.cyan(fmt.Sprintf("+%d shell", d.shells.Len())))
	}
	if !d.files.Empty() {
		line1 = append(line1, st.cyan(fmt.Sprintf("+%d files", d.files.Len())))
	}
	if info.activeRun != "" {
		badge := "● running"
		if info.canSteer {
			badge += " (steer)"
		}
		line1 = append(line1, st.cyan(badge))
	}
	if info.waiting > 0 {
		line1 = append(line1, st.yellow(fmt.Sprintf("queue %d", info.waiting)))
	}
	if drafts > 0 {
		line1 = append(line1, st.dim(fmt.Sprintf("drafts %d", drafts)))
	}
	if info.stepsTotal > 0 {
		line1 = append(line1, st.cyan(fmt.Sprintf("📋 %d/%d", info.stepsDone, info.stepsTotal)))
	}
	if info.persistent {
		line1 = append(line1, st.green("🛡 persistent"))
	}
	if d.busy != "reject" {
		line1 = append(line1, st.dim("busy="+d.busy))
	}

	// Keep whole badges when the pane shrinks. A long branch or path
	// should not crowd out shorter status indicators to its right.
	topLeft := line1[0]
	used := lineinput.VisibleWidth(topLeft)
	for _, part := range line1[1:] {
		if cost := 3 + lineinput.VisibleWidth(part); used+cost <= width {
			topLeft += st.dim(" · ") + part
			used += cost
		}
	}
	// Idle shortcuts are already the composer placeholder; only a running
	// turn needs its own hints.
	row1 := truncateANSI(topLeft, width)
	if info.activeRun != "" {
		topRight := st.dim("/queue add <msg> · /follow · /stop")
		if info.canSteer {
			topRight = st.dim("/steer <msg> · /queue add · /follow · /stop")
		}
		row1 = joinColumns(topLeft, topRight, width)
	}

	// Prefer a complete mode label to a clipped shortcut.
	mode, paint := "default mode", st.dim
	switch {
	case d.access.dangerous:
		mode, paint = "⚠ DANGEROUS mode on", st.boldRed
	case d.access.plan:
		mode, paint = "plan mode on", st.boldYellow
	case d.access.current() == policy.Auto:
		mode, paint = "auto mode on", st.green
	case d.access.display() != "":
		mode, paint = d.access.display(), st.yellow
	}
	if lineinput.VisibleWidth(mode)+3 <= width {
		mode = "▸▸ " + mode
	} else {
		mode = strings.TrimSuffix(strings.TrimSuffix(mode, " on"), " mode")
		if d.access.dangerous && width < lineinput.VisibleWidth(mode) {
			mode = "DANGEROUS"
		}
	}
	var modeRow strings.Builder
	modeRow.WriteString(paint(truncateCells(mode, width)))
	for _, hint := range []string{" (shift+tab to cycle)", " (shift+tab)"} {
		if lineinput.VisibleWidth(mode)+len(hint) <= width {
			modeRow.WriteString(st.dim(hint))
			break
		}
	}
	if info.shell {
		modeRow.Reset()
		modeRow.WriteString(st.boldMagenta(truncateCells("! shell mode", width)))
		if hint := " · runs here and sends the output to the agent"; lineinput.VisibleWidth("! shell mode"+hint) <= width {
			modeRow.WriteString(st.dim(hint))
		}
	}
	if info.showLimits {
		limitsRow := formatLimitsRow(st, info.limitSummaries(now), width)
		return row1 + "\n" + limitsRow + "\n" + modeRow.String()
	}
	return row1 + "\n" + modeRow.String()
}

// busyContextRow renders a compact single-line context bar for busyComposer so
// dir, git branch, permission mode, and context usage remain visible while a
// turn is actively running.
func (c Client) busyContextRow(d dialogue, info statusSummary, orch orchestratorState, width int) string {
	st := c.style()
	var parts []string
	if orch.enabled {
		badge := "✦ orch"
		if orch.lastRole != "" {
			badge += ":" + orch.lastRole
		}
		parts = append(parts, st.boldCyan(badge))
	} else {
		prov := d.provider
		if d.model != "" {
			prov += "/" + d.model
		}
		parts = append(parts, st.provider(field(shortTarget(prov))))
	}
	if d.dir != "" {
		parts = append(parts, st.dim(field(path.Base(d.dir))))
	}
	if branch := cmp.Or(info.branch, info.gitBranch); branch != "" {
		parts = append(parts, st.dim("⎇ "+field(branch)))
	}
	if info.hasCtx && info.capacity > 0 {
		pct := float64(info.used) * 100 / float64(info.capacity)
		ctxText := fmt.Sprintf("ctx %.0f%%", min(100, max(0, pct)))
		switch {
		case pct >= 85:
			parts = append(parts, st.red(ctxText))
		case pct >= 65:
			parts = append(parts, st.yellow(ctxText))
		default:
			parts = append(parts, st.dim(ctxText))
		}
	}
	switch {
	case d.access.dangerous:
		parts = append(parts, st.boldRed("DANGEROUS"))
	case d.access.plan:
		parts = append(parts, st.boldYellow("plan"))
	case d.access.current() == policy.Auto:
		parts = append(parts, st.green("auto"))
	}
	if len(parts) == 0 {
		return ""
	}
	row := parts[0]
	used := lineinput.VisibleWidth(row)
	for _, part := range parts[1:] {
		if cost := 3 + lineinput.VisibleWidth(part); used+cost <= width {
			row += st.dim(" · ") + part
			used += cost
		}
	}
	return truncateANSI(row, width)
}

// shortID trims a 32-hex thread ID to its first 8 characters for the footer;
// /status still shows the full ID.
func shortID(id string) string {
	if len(id) != 32 || strings.Trim(id, "0123456789abcdef") != "" {
		return id
	}
	return id[:8]
}

func joinColumns(left, right string, width int) string {
	lw := lineinput.VisibleWidth(left)
	rw := lineinput.VisibleWidth(right)
	if width >= lw+rw+2 {
		return left + strings.Repeat(" ", width-lw-rw) + right
	}
	return truncateANSI(left, width)
}

func truncateANSI(s string, maxWidth int) string {
	if len(s) <= maxWidth {
		return s
	}
	if maxWidth <= 0 {
		return ""
	}
	var b strings.Builder
	w := 0
	inEsc := false
	hasANSI := false
	for _, r := range s {
		if inEsc {
			b.WriteRune(r)
			if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') {
				inEsc = false
			}
			continue
		}
		if r == '\x1b' {
			inEsc = true
			hasANSI = true
			b.WriteRune(r)
			continue
		}
		rw := lineinput.RuneWidth(r)
		if w+rw > maxWidth {
			if hasANSI {
				b.WriteString(ansiReset)
			}
			return b.String()
		}
		b.WriteRune(r)
		w += rw
	}
	return s
}
