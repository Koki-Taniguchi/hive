package terminal

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/shell"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// Clear the visible screen only on a real terminal. Never send ANSI commands
// to transcript files, and leave the previous thread available for /resume.
func clearScreen(out io.Writer, ansi bool) {
	if ansi {
		fmt.Fprint(out, "\033[2J\033[H")
	}
	fmt.Fprintln(out, "Started a fresh session (previous history preserved; use /resume to reopen)")
}

func (c Client) resumeDialogue(ctx context.Context, dir, arg string, in lineReader) (domain.Thread, error) {
	t, _, err := c.resumeDialogueWithPrompts(ctx, dir, arg, in)
	return t, err
}

func (c Client) resumeDialogueWithPrompts(ctx context.Context, dir, arg string, in lineReader) (domain.Thread, []string, error) {
	l := launch{dir: dir, selector: arg}
	if arg == "--all" {
		l.all, l.selector = true, ""
	}
	t, err := c.selectThread(ctx, l, in)
	if err != nil || t.ID == "" {
		return t, nil, err
	}
	return c.openSelectedWithPrompts(ctx, t)
}

func (c Client) openSelected(ctx context.Context, t domain.Thread) (domain.Thread, error) {
	opened, _, err := c.openSelectedWithPrompts(ctx, t)
	return opened, err
}

func (c Client) openSelectedWithPrompts(ctx context.Context, t domain.Thread) (domain.Thread, []string, error) {
	if err := ctx.Err(); err != nil {
		return domain.Thread{}, nil, err
	}
	v, err := c.API.Call(ctx, host.Request{Op: host.Context, Thread: t.ID}, host.Events{})
	if err != nil {
		return domain.Thread{}, nil, err
	}
	if err := ctx.Err(); err != nil {
		return domain.Thread{}, nil, err
	}
	t, err = resolveSelection(t, v)
	if err != nil {
		return domain.Thread{}, nil, err
	}
	var prompts []string
	remember := func(turn domain.Turn) {
		said := []string{turn.Prompt}
		for _, step := range turn.Steers {
			if step.Delivery != agent.Rejected {
				said = append(said, step.Text)
			}
		}
		for _, p := range said {
			if p = shell.CleanText(p); strings.TrimSpace(p) != "" && !strings.HasPrefix(p, "!") {
				prompts = append(prompts, p)
			}
		}
	}
	for _, turn := range v.Timeline.Turns {
		remember(turn)
	}
	c.render(host.Context, v, "")
	if p := v.Pending; p != nil {
		// The committed context never contains a running turn. Display its
		// question once here, regardless of a concurrent completion.
		fmt.Fprintf(c.Out, "› %s\n[%s] Following active run (press Ctrl+C to detach)\n", Safe(lineinput.CollapseImages(p.Prompt)), field(p.Key))
		r, err := c.call(ctx, host.Request{Op: host.Follow, Thread: t.ID, Key: t.Active}, false, nil)
		if err != nil {
			return domain.Thread{}, nil, err
		}
		turn := r.Outcome.Turn
		remember(turn)
		done, err := completedSelection(t, turn)
		if err != nil || turn.GoalRevision <= t.GoalRevision {
			return done, prompts, err
		}
		// The final notice can supersede an automatic goal created after
		// selection. Recover both values from the same thread snapshot.
		status, err := c.checkedStatus(ctx, t.ID)
		if err != nil {
			return domain.Thread{}, nil, err
		}
		if !matchesGoalUpdate(done, status.Thread, turn) {
			return domain.Thread{}, nil, usecase.ErrChanged
		}
		return status.Thread, prompts, nil
	}
	return t, prompts, nil
}

// A turn may finish after the picker read its list. Accept exactly that
// transition, including its quota stop, checkpoint base and permission change.
// A different turn, changed checkout or newly selected provider requires a
// new selection. Nothing here writes or re-submits work.
func resolveSelection(selected domain.Thread, v host.Response) (domain.Thread, error) {
	if v.Timeline == nil {
		return domain.Thread{}, usecase.ErrChanged
	}
	current := v.Timeline.Thread
	if current != selected && current.Active != "" {
		if v.Pending == nil || !matchesGoalUpdate(selected, current, *v.Pending) {
			return domain.Thread{}, usecase.ErrChanged
		}
	} else if current != selected {
		items := v.Timeline.Turns
		if len(items) == 0 {
			return domain.Thread{}, usecase.ErrChanged
		}
		last := items[len(items)-1]
		completed, err := completedSelection(selected, last)
		if err != nil || completed != current && !matchesGoalUpdate(completed, current, last) {
			return domain.Thread{}, usecase.ErrChanged
		}
	}
	if p := v.Pending; p != nil && !matchesPending(current, *p) {
		return domain.Thread{}, usecase.ErrChanged
	}
	return current, nil
}

// While a run is active, only its recorded planner decisions may account
// for a goal change. Preserve the exact comparison for all other fields.
func matchesGoalUpdate(before, after domain.Thread, turn domain.Turn) bool {
	if !turn.Shadow || turn.GoalRevision != after.GoalRevision || turn.GoalNotice == "" {
		return false
	}
	if after.GoalAuto && turn.GoalReason == "" {
		// One turn can create an automatic goal and then update it.
		steps := after.GoalRevision - before.GoalRevision
		if before.GoalCleared || before.Goal != "" && !before.GoalAuto || steps < 1 || steps > 2 ||
			after.Goal != turn.GoalNotice || domain.ValidateGoal(after.Goal) != nil {
			return false
		}
		before.Goal, before.GoalAuto, before.GoalRevision = after.Goal, true, after.GoalRevision
		before.GoalProposal, before.GoalReason = "", ""
		return before == after
	}
	return before.ApplyGoalDraft(turn.GoalNotice, turn.GoalReason) && before == after
}

func completedSelection(selected domain.Thread, turn domain.Turn) (domain.Thread, error) {
	completed, err := selected.Finish(turn, turn.Ended)
	if err != nil {
		return domain.Thread{}, usecase.ErrChanged
	}
	return completed.Thread, nil
}
