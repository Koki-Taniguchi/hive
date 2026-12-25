package terminal

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func renderStatus(w io.Writer, v *usecase.ThreadStatus, now time.Time) {
	renderStatusStyled(w, v, now, style{})
}

func renderStatusStyled(w io.Writer, v *usecase.ThreadStatus, now time.Time, st style) {
	run := "idle"
	if v.Thread.Active != "" {
		run = "running request=" + field(v.Thread.Active)
	}
	switch v.WaitingFor {
	case "approval":
		run += " (waiting for approval)"
	case "input":
		run += " (waiting for input)"
	}
	if v.CanSteer {
		run += " (steerable)"
	}
	state := ""
	if v.Paused {
		state = " (paused)"
	} else if v.Once {
		state = " (next only)"
	}
	fmt.Fprintf(w, "%s %s  %s  queued %d%s\n", st.dim("["+field(v.Thread.ID)+"]"), st.provider(target(v.Thread.Target)), st.state(run), v.Waiting, state)
	if v.Limit != nil {
		renderLimitStyled(w, v.Limit, "Last stop  ", st)
		if at, ok := v.Limit.Reset(); ok && now.Before(at) {
			fmt.Fprintln(w, st.dim("Use /snooze reset to hide until quota resets"))
		}
	}
	if v.Thread.CompactedThrough != "" {
		fmt.Fprintf(w, "Compacted through  request=%s\n", field(v.Thread.CompactedThrough))
	}
	if v.RunningTools+v.FinishedTools > 0 {
		fmt.Fprintf(w, "Tools       running %d  finished %d\n", v.RunningTools, v.FinishedTools)
	}
	if v.Thread.Plan {
		fmt.Fprintln(w, "Mode        plan")
	}
	fmt.Fprintf(w, "Permission  %s\n", field(v.Thread.Permission.Name()))
	if v.Thread.Dir() != "" {
		fmt.Fprintf(w, "Workspace   %s  %s  session %d  %d turns\n", field(v.Thread.Dir()), field(v.Thread.Workspace.Branch), v.Thread.Epoch, v.Thread.Head)
	}
}

func renderQueue(w io.Writer, v *usecase.QueueView) {
	label := "active"
	switch {
	case len(v.Items) == 0:
		label = "queue is empty"
	case v.Paused:
		label = "paused"
	case v.Once:
		label = "running head only"
	}
	fmt.Fprintf(w, "[%s] %s  (%d)\n", field(v.Thread), label, len(v.Items))
	for i, item := range v.Items {
		fmt.Fprintf(w, "%d. request=%s  %s\n", i+1, field(item.Key), field(lineinput.CollapseImages(item.Text)))
	}
}

func renderThreads(w io.Writer, threads []domain.Thread) {
	renderThreadsStyled(w, threads, style{})
}

func renderThreadsStyled(w io.Writer, threads []domain.Thread, st style) {
	if len(threads) == 0 {
		fmt.Fprintln(w, st.dim("No threads"))
	}
	for _, v := range threads {
		state := "idle"
		if v.Active != "" {
			state = "running request=" + field(v.Active)
		} else if v.LimitedBy != "" {
			state = "rate-limited"
		}
		if v.Layout.Section != "" {
			state += " · " + field(string(v.Layout.Section))
			if !v.Layout.Until.IsZero() {
				state += " " + v.Layout.Until.Local().Format(time.RFC3339)
			}
		}
		title := field(v.Title)
		if v.DelegatedBy != "" {
			title = "↳ " + field(v.Parent) + "  " + title
		}
		if v.Layout.Pinned {
			title = "★ " + title
		}
		fmt.Fprintf(w, "%s  %s  %s  %d  %s  %s  %s\n",
			st.bold(field(v.ID)), st.dim(v.Updated.Local().Format("01-02 15:04")), st.provider(target(v.Target)), v.Head, st.state(state), title, st.dim(field(v.Dir())))
	}
}

func renderNotes(w io.Writer, m *domain.Memory) {
	if m.AutoSince != 0 {
		fmt.Fprintln(w, "Auto-memory is enabled")
	}
	fmt.Fprintf(w, "%s  %d notes  rev=%d\n", field(m.Project), len(m.Notes), m.Revision)
	for _, name := range slices.Sorted(maps.Keys(m.Notes)) {
		fmt.Fprintf(w, "[%s] %s\n", field(name), Safe(m.Notes[name]))
		if by, ok := m.Authors[name]; ok {
			writer := "user"
			if by.Provider != "" {
				writer = fmt.Sprintf("%s thread=%s run=%s", field(by.Provider), field(by.Thread), field(by.Run))
			}
			if by.FromPrompt {
				writer = "auto-saved from prompt  " + writer
			}
			fmt.Fprintf(w, "  %s  %s\n", writer, by.At.Format(time.RFC3339))
		}
	}
}
