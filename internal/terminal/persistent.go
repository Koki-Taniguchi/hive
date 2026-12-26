package terminal

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/guardian"
)

// persistentGuardian manages a long-lived Guardian shadow reviewer for the
// interactive session, modeled on Codex's guardian-v3 persistent mode.
type persistentGuardian struct {
	enabled      bool
	advisory     bool
	goal, prompt string
	goalCleared  bool
	shownGoal    goalNotice
	rules        []string // Explicit approval rules live for the interactive session.
	resolve      func(path string) (string, bool)
	restricted   func() // called when the user may have forbidden something
	reviewer     *guardian.PersistentReviewer
	seq          atomic.Uint64
}

func newPersistentGuardian(enabled bool) *persistentGuardian {
	pg := &persistentGuardian{}
	if enabled {
		pg.enable()
	}
	return pg
}

func (pg *persistentGuardian) initReviewer() {
	if pg.reviewer != nil {
		return
	}
	session := guardian.NewHeuristicSession()
	session.Resolve = func(path string) (string, bool) {
		if pg.resolve == nil {
			return path, true
		}
		return pg.resolve(path)
	}
	pg.reviewer = guardian.NewPersistentReviewer(session, guardian.NewBoard(), guardian.DefaultThresholds())
	for _, rule := range pg.rules {
		pg.reviewer.PostPolicyRule(rule)
	}
}

func (pg *persistentGuardian) enable() {
	pg.initReviewer()
	pg.enabled = true
}

func (pg *persistentGuardian) disable() {
	pg.enabled = false
}

func (pg *persistentGuardian) close() {
	if pg == nil || pg.reviewer == nil {
		return
	}
	_ = pg.reviewer.Close()
}

// decides reports whether the user started hive with --persistent, which lets
// the guardian answer clear approval requests.
func (pg *persistentGuardian) decides() bool {
	return pg != nil && pg.enabled && !pg.advisory
}

func (pg *persistentGuardian) recordUserPrompt(prompt string) {
	if pg == nil || !pg.enabled || pg.reviewer == nil || strings.TrimSpace(prompt) == "" {
		return
	}
	pg.reviewer.PostUserInstruction(prompt)
	if guardian.StatesRestriction(prompt) {
		pg.withdrawAllowances()
	}
}

// withdrawAllowances ends each "always allow" of a time when the restriction
// did not exist yet.
func (pg *persistentGuardian) withdrawAllowances() {
	if pg.decides() && pg.restricted != nil {
		pg.restricted()
	}
}

// recall restores what the user said earlier in a resumed conversation, since a
// restriction in it still stands.
func (pg *persistentGuardian) recall(prompts []string) {
	for _, p := range prompts {
		pg.recordUserPrompt(p)
	}
}

func (pg *persistentGuardian) addRule(rule string) {
	if pg == nil {
		return
	}
	pg.initReviewer()
	pg.reviewer.PostPolicyRule(rule)
	pg.rules = append(pg.rules, rule) // the board may shorten its copy
	pg.withdrawAllowances()
}

// evaluatePersistentApproval also reports whether the user must answer, even if
// they have allowed the tool for the session.
func (c Client) evaluatePersistentApproval(ctx context.Context, pg *persistentGuardian, threadID string, a agent.Approval) (dec agent.Decision, handled, mustAsk bool) {
	if pg == nil || !pg.enabled || pg.reviewer == nil {
		return agent.Decision{}, false, false
	}
	st := c.style()
	reviewID := fmt.Sprintf("rev-%d", pg.seq.Add(1))
	res := pg.reviewer.Review(ctx, guardian.ReviewRequest{
		ReviewID: reviewID,
		Action:   a.Action,
		Details:  a.Details,
		Thread:   threadID,
		Dir:      a.Dir,
	})
	// Default shadow review never grants permission. Explicit --persistent
	// retains the existing opt-in behavior for automatic approval decisions.
	if pg.advisory {
		fmt.Fprintf(c.Err, "  %s %s\n", st.dim("Guardian suggests "+string(res.Decision)), st.dim(field(res.Reason)))
		return agent.Decision{}, false, false
	}
	switch res.Decision {
	case guardian.DecisionAllow:
		fmt.Fprintf(c.Err, "  %s %s\n", st.green("🛡"), st.dim(fmt.Sprintf("Guardian allowed (risk %d/100) · %s", res.Risk, field(res.Reason))))
		return agent.Decision{Allow: true}, true, false
	case guardian.DecisionDeny:
		fmt.Fprintf(c.Err, "  %s %s\n", st.red("🛡"), st.red(fmt.Sprintf("Guardian denied (risk %d/100) · %s", res.Risk, field(res.Reason))))
		return agent.Decision{Allow: false, Message: "Guardian denied: " + res.Reason}, true, false
	default:
		fmt.Fprintf(c.Err, "  %s %s\n", st.yellow("🛡"), st.yellow(fmt.Sprintf("Guardian escalated (risk %d/100) · %s", res.Risk, field(res.Reason))))
		return agent.Decision{}, false, res.Restricted
	}
}

func (c Client) handlePersistent(pg *persistentGuardian, arg string) {
	st := c.style()
	sub, rest := split(arg)
	switch sub {
	case "":
		if pg.enabled {
			pg.disable()
			fmt.Fprintln(c.Out, st.dim("Persistent Guardian mode off"))
			return
		}
		pg.enable()
		fmt.Fprintln(c.Out, st.green("🛡 Persistent Guardian mode enabled (shadow review with session evidence board)"))
	case "on":
		pg.enable()
		fmt.Fprintln(c.Out, st.green("🛡 Persistent Guardian mode enabled (shadow review with session evidence board)"))
	case "off":
		pg.disable()
		fmt.Fprintln(c.Out, st.dim("Persistent Guardian mode off"))
	case "status":
		state := "OFF"
		if pg.enabled {
			state = "ON"
		}
		if pg.reviewer == nil {
			fmt.Fprintf(c.Out, "Persistent Guardian  %s  (not initialized)\n", st.cyan(state))
			return
		}
		if pg.advisory {
			fmt.Fprintln(c.Out, "Shadow review only. No change to approval permissions.")
		}
		warm := "cold"
		if pg.reviewer.HasPriorContext() {
			warm = "warm"
		}
		th := pg.reviewer.Thresholds()
		fmt.Fprintf(c.Out, "Persistent Guardian  %s  context=%s  board=%d posts  thresholds=allow<=%d/deny>=%d\n",
			st.cyan(state), warm, pg.reviewer.Board().Len(), th.AllowMaxRisk, th.DenyMinRisk)
		fmt.Fprintf(c.Out, "  reviews=%d  allowed=%d  denied=%d  escalated=%d\n",
			pg.reviewer.ReviewsCount(), pg.reviewer.AllowedCount(), pg.reviewer.DeniedCount(), pg.reviewer.EscalatedCount())
	case "rule":
		if strings.TrimSpace(rest) == "" {
			fmt.Fprintln(c.Err, "/persistent rule <policy instruction>")
			return
		}
		pg.addRule(rest)
		if !pg.enabled {
			fmt.Fprintf(c.Out, "%s %s %s\n", st.green("🛡 Recorded persistent rule:"), field(rest), st.dim("(off; run /persistent on to enable)"))
			return
		}
		fmt.Fprintf(c.Out, "%s %s\n", st.green("🛡 Recorded persistent rule:"), field(rest))
	default:
		fmt.Fprintln(c.Err, "/persistent [on|off|status|rule <text>]")
	}
}
