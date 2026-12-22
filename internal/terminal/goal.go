package terminal

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/guardian"
	"github.com/Koki-Taniguchi/hive/internal/host"
)

// Keep user goals separate from approval rules. Replacing a goal must
// retire the old text immediately, without granting any new authority.
func (pg *persistentGuardian) reset(goal string) {
	pg.close()
	pg.reviewer = nil
	pg.goal, pg.prompt = goal, ""
	pg.goalCleared, pg.shownGoal = false, goalNotice{}
	if pg.enabled {
		pg.enable()
	}
}

func (pg *persistentGuardian) prepare(q *host.Request) {
	if q.Op != host.Send && q.Op != host.Enqueue {
		return
	}
	q.Submit.Shadow = pg.enabled
	if q.Submit.Thread == "" {
		q.Submit.InitialGoal = pg.goal
		q.Submit.InitialGoalCleared = pg.goalCleared
	}
	if q.Op == host.Send && !q.Submit.SkipAutoGoal {
		pg.prompt = guardian.SanitizeSingleLine(q.Submit.Text, guardian.DefaultMaxPostBytes)
	}
}

func (pg *persistentGuardian) reference() string {
	if pg.goal != "" {
		return pg.goal
	}
	return pg.prompt
}

func goalTitles(steps []activity.Step) []string {
	var titles []string
	for _, step := range steps {
		if step.Status == activity.StepInProgress || step.Status == activity.StepPending {
			titles = append(titles, step.Title)
		}
	}
	return titles
}

func (c Client) showGoalWarnings(warnings []string) {
	for _, warning := range warnings {
		fmt.Fprintln(c.Err, c.style().yellow("Guardian · "+field(warning)))
	}
}

const goalUsage = "/goal [status | set <text> | check [proposed work] | clear | accept | reject]"

// Only a displayed proposal can be acted on. A silent read (e.g. /goal
// check) must not authorize a decision about a different revision.
type goalNotice struct {
	text, reason string
	revision     uint64
}

func proposal(t domain.Thread) goalNotice {
	return goalNotice{t.GoalProposal, t.GoalReason, t.GoalRevision}
}

func hasGoalState(t domain.Thread) bool {
	return t.Goal != "" || t.GoalCleared || t.GoalProposal != ""
}

func (c Client) showProposal(w io.Writer, pg *persistentGuardian, n goalNotice) {
	pg.shownGoal = goalNotice{}
	if n.text == "" || n.reason == "" || n.revision == 0 || domain.ValidateGoal(n.text) != nil || domain.ValidateGoal(n.reason) != nil {
		fmt.Fprintln(w, "Goal proposal hidden because it failed validation.")
		return
	}
	st := c.style()
	if _, err := fmt.Fprintf(w, "%s %s\n%s %s\n%s\n", st.cyan("Proposed goal ·"), field(n.text), st.dim("Reason ·"), field(n.reason),
		"Use /goal accept or /goal reject when idle. Until then, the goal stays unchanged."); err == nil {
		pg.shownGoal = n
	}
}

func (c Client) announceGoal(pg *persistentGuardian, n goalNotice) {
	if n.reason != "" {
		c.showProposal(c.Err, pg, n)
		return
	}
	if n.text != "" && domain.ValidateGoal(n.text) == nil {
		pg.goal, pg.goalCleared, pg.shownGoal = n.text, false, goalNotice{}
		fmt.Fprintf(c.Err, "%s %s\n%s\n", c.style().cyan("Automatic goal ·"), field(n.text),
			c.style().dim("Use /goal set <text> to edit or /goal clear to stop automatic goals."))
	}
}

func (c Client) showGoal(pg *persistentGuardian, t domain.Thread) {
	pg.goal, pg.goalCleared, pg.shownGoal = t.Goal, t.GoalCleared, goalNotice{}
	switch {
	case t.Goal == "" && t.GoalCleared:
		fmt.Fprintln(c.Out, "No pinned goal. Automatic goal creation is off. Use /goal set <text> to set one.")
	case t.Goal == "" && pg.enabled:
		fmt.Fprintln(c.Out, "No pinned goal. The planner can draft one from your next task.")
	case t.Goal == "":
		fmt.Fprintln(c.Out, "No pinned goal. Use /goal set <text> to set one.")
	case domain.ValidateGoal(t.Goal) != nil:
		fmt.Fprintln(c.Out, "Goal hidden because it failed validation.")
	case t.ID == "":
		fmt.Fprintln(c.Out, "Goal (saved on first send) · "+field(t.Goal))
	case t.GoalAuto:
		fmt.Fprintln(c.Out, "Automatic goal · "+field(t.Goal))
	default:
		fmt.Fprintln(c.Out, "Goal · "+field(t.Goal))
	}
	if t.GoalProposal != "" {
		c.showProposal(c.Out, pg, proposal(t))
	}
}

func (c Client) resolveGoal(ctx context.Context, pg *persistentGuardian, t domain.Thread, accept bool) {
	switch {
	case t.ID == "" || t.GoalProposal == "":
		pg.shownGoal = goalNotice{}
		fmt.Fprintln(c.Err, "No pending goal proposal.")
		return
	case pg.shownGoal != proposal(t):
		fmt.Fprintln(c.Err, "Review the current proposal before deciding.")
		c.showGoal(pg, t)
		return
	case t.Active != "":
		fmt.Fprintln(c.Err, "Wait until the thread is idle to accept or reject a goal.")
		return
	}
	q := host.Request{Op: host.ResolveGoal, Thread: t.ID, Accept: &accept, Expected: &t.GoalRevision}
	if _, err := c.API.Call(ctx, q, host.Events{}); err != nil {
		fmt.Fprintln(c.Err, Safe(err.Error()))
		return
	}
	pg.shownGoal = goalNotice{}
	if accept {
		pg.goal = t.GoalProposal
		fmt.Fprintln(c.Out, "Goal accepted · "+field(pg.goal))
	} else {
		fmt.Fprintln(c.Out, "Goal proposal rejected. Current goal unchanged.")
	}
}

func (c Client) handleGoal(ctx context.Context, d dialogue, pg *persistentGuardian, steps *stepTracker, arg string) {
	cmd, text := split(strings.TrimSpace(arg))
	switch cmd {
	case "set":
		if text == "" {
			fmt.Fprintln(c.Err, goalUsage)
			return
		}
		if err := domain.ValidateGoal(text); err != nil {
			fmt.Fprintln(c.Err, Safe(err.Error()))
			return
		}
	case "check":
	case "", "status", "clear", "accept", "reject":
		if text != "" {
			fmt.Fprintln(c.Err, goalUsage)
			return
		}
	default:
		fmt.Fprintln(c.Err, goalUsage)
		return
	}
	t := domain.Thread{Goal: pg.goal, GoalCleared: pg.goalCleared}
	stored := d.id != "" && !d.fork
	if stored {
		status, err := c.checkedStatus(ctx, d.id)
		if err != nil {
			fmt.Fprintln(c.Err, Safe(err.Error()))
			return
		}
		t = status.Thread
		pg.goal, pg.goalCleared = t.Goal, t.GoalCleared
	}
	switch cmd {
	case "accept", "reject":
		c.resolveGoal(ctx, pg, t, cmd == "accept")
		return
	case "set", "clear":
		if stored {
			q := host.Request{Op: host.SetGoal, Thread: d.id, Value: &text, Expected: &t.GoalRevision}
			if _, err := c.API.Call(ctx, q, host.Events{}); err != nil {
				fmt.Fprintln(c.Err, Safe(err.Error()))
				return
			}
		}
		t = domain.Thread{ID: t.ID, Goal: text}
		if text == "" {
			pg.goal, pg.goalCleared, pg.shownGoal = "", true, goalNotice{}
			fmt.Fprintln(c.Out, "Goal cleared. Automatic goal creation is off for this conversation.")
			return
		}
	case "check":
		if pg.reference() == "" {
			fmt.Fprintln(c.Err, "Set a goal or send a task first.")
			return
		}
		titles := goalTitles(steps.snapshot())
		if text != "" {
			titles = []string{text}
		}
		if len(titles) == 0 {
			fmt.Fprintln(c.Err, "No pending steps. Use /goal check <proposed work>.")
			return
		}
		warnings := guardian.LintGoal(pg.reference(), titles)
		if len(warnings) == 0 {
			fmt.Fprintln(c.Out, "No goal conflicts detected by local checks.")
		}
		c.showGoalWarnings(warnings)
		return
	}
	c.showGoal(pg, t)
	if !pg.enabled {
		fmt.Fprintln(c.Out, "Automatic checks are off. Use /persistent on to resume.")
	}
}
