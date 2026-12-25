package terminal

import (
	"fmt"
	"strings"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func (c Client) renderTurn(result *usecase.Outcome, streamed string) {
	c.renderTurnWithNote(result, streamed, "")
}

func (c Client) renderTurnWithNote(result *usecase.Outcome, streamed, workerNote string) {
	w, t, st := c.Out, result.Turn, c.style()
	text := t.Reply.Text
	if c.activityMode() == "final" && t.Status == domain.Completed {
		text = t.Reply.FinalText()
	}
	if text != "" && text != streamed {
		if streamed != "" {
			corrected := "[Final response]"
			if st.on {
				corrected = "── Final response ──"
			}
			fmt.Fprintln(w, st.dim(corrected))
		}
		fmt.Fprintln(w, c.renderMarkdown(text))
	}
	if st.on {
		c.turnSummaryWithNote(t, result.Replayed, workerNote)
	} else {
		label := string(t.Status)
		if t.Plan {
			label += " plan"
		}
		if t.At.Permission != "" {
			label += " " + t.At.Permission.Name()
		}
		if result.Replayed {
			label += " (replay)"
		}
		fmt.Fprintf(c.Err, "%s %s  %s  %s  %s\n",
			st.dim("["+field(t.At.Thread)+"]"), st.state(field(label)), st.provider(target(t.At.Target)), st.dim(field(string(t.Route))), st.dim("request="+field(t.Key)))
	}
	if t.Excerpt {
		fmt.Fprintln(c.Err, st.yellow(fmt.Sprintf("Excerpted prior turns for handoff (%d omitted)", t.Omitted)))
	} else if t.Omitted != 0 {
		fmt.Fprintln(c.Err, st.dim(fmt.Sprintf("Omitted %d prior turns for handoff", t.Omitted)))
	}
	if t.SettingsWarning {
		fmt.Fprintln(c.Err, st.yellow("Could not load userdata/settings.json; using defaults. Check settings and permissions."))
	}
	if t.ToolWarning != "" {
		fmt.Fprintln(c.Err, st.yellow("MCP"), Safe(t.ToolWarning))
	}
	if t.MemoryNote != "" {
		fmt.Fprintf(c.Err, "%s  %s  %s\n", st.green("Saved memory"), field(t.MemoryNote), st.dim("view with /memory"))
	}
	if t.MemorySkipped {
		fmt.Fprintln(c.Err, st.yellow("Skipped auto-memory: note limit reached"))
	}
	if t.CaptureError != "" {
		fmt.Fprintln(c.Err, st.yellow("Checkpoint failed"), Safe(t.CaptureError))
	}
	renderFailureStyled(c.Err, t, st)
}

// turnSummary closes a turn with one line: "● claude/opus · 12s · 705 tokens".
// Thread and request IDs stay available through /status and /context.
func (c Client) turnSummary(t domain.Turn, replayed bool) {
	c.turnSummaryWithNote(t, replayed, "")
}

func (c Client) turnSummaryWithNote(t domain.Turn, replayed bool, workerNote string) {
	st := c.style()
	var notes []string
	if t.Status != domain.Completed {
		notes = append(notes, st.state(field(string(t.Status))))
	}
	if t.Plan {
		notes = append(notes, "plan")
	}
	if p := t.At.Permission; p != "" && p != policy.Default {
		notes = append(notes, field(p.Name()))
	}
	if replayed {
		notes = append(notes, "replay")
	}
	if d := t.Ended.Sub(t.Started); !t.Started.IsZero() && d > 0 {
		notes = append(notes, turnElapsed(d))
	}
	if n := t.Reply.Usage.Tokens; n != nil {
		notes = append(notes, tokenCount(*n)+" tokens")
	}
	if workerNote != "" {
		if strings.Contains(workerNote, "conflict") || strings.Contains(workerNote, "failed") {
			notes = append(notes, st.yellow(field(workerNote)))
		} else {
			notes = append(notes, field(workerNote))
		}
	}
	// Prefer the resolved full model ID reported by the provider so aliases
	// like "opus" display as the exact version that ran (e.g. claude-opus-5-6).
	who := t.At.Target
	if t.Reply.Usage.Model != "" {
		who.Model = t.Reply.Usage.Model
	}
	var line strings.Builder
	line.WriteString(st.tone(string(t.Status))("●") + " " + st.provider(shortTarget(target(who))))
	for _, note := range notes {
		line.WriteString(st.dim(" · ") + note)
	}
	fmt.Fprintf(c.Err, "\n%s\n", line.String())
}

// turnElapsed reads like "8s", "2m05s" or "1h02m".
func turnElapsed(d time.Duration) string {
	s := int(d.Round(time.Second) / time.Second)
	switch {
	case s < 60:
		return fmt.Sprintf("%ds", s)
	case s < 3600:
		return fmt.Sprintf("%dm%02ds", s/60, s%60)
	default:
		return fmt.Sprintf("%dh%02dm", s/3600, s%3600/60)
	}
}

// tokenCount reads like "705", "12.3k" or "1.2M".
func tokenCount(n int64) string {
	switch {
	case n < 1000:
		return fmt.Sprint(n)
	case n < 999_950:
		return fmt.Sprintf("%.1fk", float64(n)/1000)
	default:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	}
}

func (c Client) renderTimeline(op host.Op, v *usecase.Timeline, pending *domain.Turn) {
	w, st := c.Out, c.style()
	fmt.Fprintf(w, "%s %s  %s  %s\n", st.dim("["+field(v.Thread.ID)+"]"), st.bold(field(v.Thread.Title)), st.provider(target(v.Thread.Target)), st.dim(field(v.Thread.Dir())))
	if origin := v.Thread.Import; origin.Provider != "" {
		fmt.Fprintf(w, "Imported %d turns from %s (%d omitted)\n", origin.Read-origin.Omitted, field(origin.Provider), origin.Omitted)
	}
	if v.Thread.DelegatedBy != "" {
		fmt.Fprintf(w, "Delegated by %s  run=%s\n", field(v.Thread.Parent), field(v.Thread.DelegatedBy))
	} else if v.Thread.Parent != "" || v.Thread.Prefix != "" {
		fmt.Fprintf(w, "parent=%s  prefix=%s\n", field(v.Thread.Parent), field(v.Thread.Prefix))
	}
	if v.Thread.Workspace.Branch != "" {
		fmt.Fprintf(w, "branch=%s  project=%s\n", field(v.Thread.Workspace.Branch), field(v.Thread.Project))
	}
	var epoch uint64
	var source string
	userText := func(text string) string {
		if op == host.Show {
			return text // the full history also tells where an image is
		}
		return lineinput.CollapseImages(text)
	}
	for _, turn := range v.Turns {
		if source != turn.At.Thread && turn.At.Thread != "" && turn.At.Thread != v.Thread.ID {
			fmt.Fprintf(w, "--- Handoff from %s ---\n", field(turn.At.Thread))
		}
		if epoch != turn.At.Epoch || source != turn.At.Thread {
			source = turn.At.Thread
			epoch = turn.At.Epoch
			fmt.Fprintln(w, st.dim(fmt.Sprintf("--- Session %d ---", epoch)))
		}
		if turn.Route == policy.Imported {
			fmt.Fprintf(w, "%s\n", st.dim(fmt.Sprintf("[Imported %s / %s]", target(turn.At.Target), field(turn.Key))))
			if turn.Prompt != "" {
				fmt.Fprintf(w, "%s %s\n", st.boldCyan("›"), Safe(userText(turn.Prompt)))
			}
		} else {
			mode := ""
			if turn.Plan {
				mode = " plan"
			}
			fmt.Fprintf(w, "%s %s\n[%s%s / %s / %s]\n", st.boldCyan("›"), Safe(userText(turn.Prompt)), st.provider(target(turn.At.Target)), mode, st.state(field(string(turn.Status))), st.dim(field(turn.Key)))
		}
		if turn.ShellContext != "" && op == host.Show {
			fmt.Fprintln(w, st.dim(Safe(strings.TrimSpace(turn.ShellContext))))
		}
		for _, ref := range turn.Files {
			fmt.Fprintf(w, "  ↳ file %s\n", fileLabel(ref))
		}
		for _, extra := range turn.Steers {
			fmt.Fprintf(w, "  ↳ steer %s [%s] %s\n", field(extra.Key), field(string(extra.Delivery)), field(userText(extra.Text)))
		}
		c.pastActivity(w, turn.Reply.Activity, op == host.Show)
		if turn.Reply.Text != "" {
			text := turn.Reply.Text
			if c.activityMode() == "final" && turn.Status == domain.Completed && op != host.Show {
				text = turn.Reply.FinalText()
			}
			fmt.Fprintln(w, c.renderMarkdown(text))
		}
		if turn.CaptureError != "" {
			fmt.Fprintln(w, "Checkpoint failed", Safe(turn.CaptureError))
		}
		renderFailureStyled(w, turn, st)
	}
	if v.Thread.Active != "" && pending == nil && op == host.Context {
		fmt.Fprintf(w, "Running request=%s (check progress in originating terminal)\n", field(v.Thread.Active))
	} else if (v.Thread.Active == "" || op == host.Show) && (epoch != v.Thread.Epoch || source != v.Thread.ID) {
		fmt.Fprintf(w, "--- Session %d (no turns yet) ---\n", v.Thread.Epoch)
	}
}
