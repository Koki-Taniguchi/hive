package terminal

import (
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func number(n *int64) string {
	if n == nil {
		return "?"
	}
	return strconv.FormatInt(*n, 10)
}
func renderFailure(w io.Writer, t domain.Turn) {
	renderFailureStyled(w, t, style{})
}

func renderFailureStyled(w io.Writer, t domain.Turn, st style) {
	if l := t.Reply.Usage.Limit; l != nil {
		renderLimitStyled(w, l, "", st)
	} else if t.Failure != "" {
		fmt.Fprintln(w, st.red(Safe(t.Failure)))
	}
}

func renderLimit(w io.Writer, l *agent.StopLimit, prefix string) {
	renderLimitStyled(w, l, prefix, style{})
}

func renderLimitStyled(w io.Writer, l *agent.StopLimit, prefix string, st style) {
	renderLimitAt(w, l, prefix, st, time.Time{})
}

func resetTime(at *time.Time, now time.Time) string {
	if at == nil {
		return "unknown"
	}
	when := at.Local().Format(time.RFC3339)
	if now.IsZero() || !at.After(now) {
		return when
	}
	left := formatLimitDuration(at.Sub(now))
	return when + " (in " + left + ")"
}

func renderLimitAt(w io.Writer, l *agent.StopLimit, prefix string, st style, now time.Time) {
	fmt.Fprintln(w, st.red(prefix+l.Error()))
	if len(l.Windows) == 0 {
		fmt.Fprintln(w, "  reset time unknown")
	}
	for _, win := range l.Windows {
		when := resetTime(win.ResetsAt, now)
		fmt.Fprintf(w, "  window  %s  resets %s\n", field(win.Name), when)
	}
}

func renderUsage(w io.Writer, v usecase.Observation, now time.Time) {
	renderUsageStyled(w, v, now, style{})
}

func renderUsageStyled(w io.Writer, v usecase.Observation, now time.Time, st style) {
	u := v.Usage
	if u.Model != "" {
		v.Target.Model = u.Model
	}
	if v.Ended.IsZero() {
		fmt.Fprintf(w, "%s  %s\n", st.provider(target(v.Target)), st.dim("["+field(v.Target.Profile[:min(len(v.Target.Profile), 8)])+"]"))
	} else {
		fmt.Fprintf(w, "%s  %s  %s\n", st.provider(target(v.Target)), st.dim("["+field(v.Thread)+"]"), st.dim(v.Ended.Local().Format(time.RFC3339)))
		fmt.Fprintf(w, "  turn %s  session %s  context %s/%s tokens\n", number(u.Tokens), number(u.SessionTokens), number(u.Context), number(u.Capacity))
	}
	if u.Limit != nil {
		renderLimitAt(w, u.Limit, "  last run  ", st, now)
	}
	for _, pause := range v.Pauses {
		scope := "provider"
		if pause.Inferred {
			scope = "supervisor report, " + field(pause.Model)
			if pause.Model == "" {
				scope = "supervisor report, default model"
			}
		}
		fmt.Fprintf(w, "  automatic routing paused until %s (%s, %s)\n", pause.Until.Local().Format(time.RFC3339), scope, field(string(pause.Kind)))
	}
	if v.Check != "" {
		msg := refreshMessage(v.Check)
		fmt.Fprintln(w, "  "+msg)
	}
	if len(u.Limits) == 0 {
		if v.Check == "" {
			fmt.Fprintln(w, "  quota not fetched")
		}
	} else if !v.LimitsAt.Equal(v.Ended) || v.Check != "" {
		fmt.Fprintf(w, "  quota fetched %s\n", v.LimitsAt.Local().Format(time.RFC3339))
	}
	if !v.AccountAt.IsZero() {
		fmt.Fprintf(w, "  plan %s", v.AccountAt.Local().Format(time.RFC3339))
		if v.Allowed != nil {
			if *v.Allowed {
				fmt.Fprint(w, "  available")
			} else {
				fmt.Fprint(w, "  unavailable")
			}
		}
		if v.Resets != nil {
			fmt.Fprintf(w, "  reset credits %d", *v.Resets)
		}
		fmt.Fprintln(w)
	}
	for _, q := range u.Limits {
		when := resetTime(q.ResetsAt, now)
		state := ""
		if q.ResetsAt != nil && !q.ResetsAt.After(now) {
			state = " (past reset time; refresh to update)"
		} else if q.UsedPercent >= 100 {
			state = " (limit reached)"
		}
		fmt.Fprintf(w, "  %s  %sused %.1f%%  left %.1f%%  resets %s%s\n", field(q.Name), st.usageBar(q.UsedPercent), q.UsedPercent, max(0, 100-q.UsedPercent), when, st.yellow(state))
	}
}

func refreshMessage(state string) string {
	switch state {
	case "updated":
		return "quota updated"
	case "unavailable":
		return "fetch failed (check login status or network)"
	case "no_data":
		return "no quota data in response"
	case "unsupported":
		return "provider does not support quota fetch"
	case "busy":
		return "provider update in progress"
	case "disabled":
		return "provider blocked by managed policy"
	case "not_installed":
		return "provider CLI not installed"
	default:
		return "quota fetch status unknown"
	}
}
