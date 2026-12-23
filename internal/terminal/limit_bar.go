package terminal

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

var statusBarLimitProviders = [...]string{"claude", "codex", "agy"}

const limitsCacheTTL = 15 * time.Second

const (
	agyProbeInterval = 5 * time.Minute
	agyProbeTimeout  = 20 * time.Second
)

type limitState uint8

const (
	limitUnknown limitState = iota
	limitActive
	limitOK
	limitPaused
	limitStale
	limitReached
)

type windowRemain struct {
	usedPct   float64
	leftPct   float64
	exhausted bool
	resetsIn  time.Duration
}

type providerLimitSummary struct {
	provider  string
	state     limitState
	usedPct   float64
	leftPct   float64
	windowTag string
	win5h     *windowRemain
	win7d     *windowRemain
	resetsIn  time.Duration
	hasPaused bool
}

func isStatusBarLimitProvider(name string) (string, bool) {
	p := policy.CanonicalProvider(name)
	for _, want := range statusBarLimitProviders {
		if p == want {
			return p, true
		}
	}
	return "", false
}

func observationStamp(v usecase.Observation) time.Time {
	t := v.Ended
	if v.LimitsAt.After(t) {
		t = v.LimitsAt
	}
	if v.AccountAt.After(t) {
		t = v.AccountAt
	}
	return t
}

func (s *statusSummary) observeUsage(rows []usecase.Observation, replace bool) {
	if replace || s.limits == nil {
		s.limits = make(map[string]usecase.Observation, len(statusBarLimitProviders))
	}
	seen := make(map[string]bool, len(statusBarLimitProviders))
	for _, obs := range rows {
		p, ok := isStatusBarLimitProvider(obs.Target.Provider)
		if !ok {
			continue
		}
		obs.Target.Provider = p
		if prev, exists := s.limits[p]; exists && seen[p] && observationStamp(prev).After(observationStamp(obs)) {
			continue
		}
		s.limits[p] = obs
		seen[p] = true
	}
}

func (s *statusSummary) observeTurnLimit(t domain.Turn) {
	p, ok := isStatusBarLimitProvider(t.At.Target.Provider)
	if !ok {
		return
	}
	u := t.Reply.Usage
	if len(u.Limits) == 0 && u.Limit == nil {
		return
	}
	if s.limits == nil {
		s.limits = make(map[string]usecase.Observation, len(statusBarLimitProviders))
	}
	obs := s.limits[p]
	if !t.Ended.Before(obs.Ended) {
		obs.Target = t.At.Target
		obs.Target.Provider = p
		obs.Ended = t.Ended
		obs.Usage.Limit = u.Limit
	}
	if len(u.Limits) > 0 && !t.Ended.Before(obs.LimitsAt) {
		obs.Usage.Limits = slices.Clone(u.Limits)
		obs.LimitsAt = t.Ended
		obs.Source = "turn"
		if !slices.ContainsFunc(u.Limits, func(q agent.Quota) bool { return q.UsedPercent >= 95 }) {
			obs.Pauses = nil
		}
	}
	s.limits[p] = obs
}

// agyProbe reads the agy account quota in the background. agy turns never
// report quota windows, so without it the status bar has nothing to show.
// All methods belong to the UI goroutine. The worker only sends its result.
type agyProbe struct {
	done   chan []usecase.Observation // nil while idle
	next   time.Time
	cancel context.CancelFunc
	worker sync.WaitGroup
}

func (p *agyProbe) due(s statusSummary, now time.Time) bool {
	return p.done == nil && !now.Before(p.next) && agyQuotaOutdated(s.limits["agy"], now)
}

// start never blocks. It runs at most one probe at a time and one per
// agyProbeInterval, whether or not the previous probe succeeded. The worker
// calls notify, if set, once collect can return the result.
func (p *agyProbe) start(ctx context.Context, api host.Executor, s statusSummary, now time.Time, notify func()) bool {
	if !p.due(s, now) {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, agyProbeTimeout)
	done := make(chan []usecase.Observation, 1)
	p.done, p.cancel, p.next = done, cancel, now.Add(agyProbeInterval)
	p.worker.Go(func() {
		defer cancel()
		r, err := api.Call(ctx, host.Request{Op: host.Usage, Provider: "agy", Refresh: true, Background: true}, host.Events{})
		if err != nil {
			r.Usage = nil
		}
		done <- r.Usage
		if notify != nil {
			notify()
		}
	})
	return true
}

// collect applies a finished probe without waiting for a running one. It
// reports whether it applied any rows. A failed probe keeps the old limits.
func (p *agyProbe) collect(s *statusSummary) bool {
	var rows []usecase.Observation
	select {
	case rows = <-p.done:
		p.done = nil
	default:
		return false
	}
	rows = slices.DeleteFunc(rows, func(v usecase.Observation) bool {
		// A turn may have ended after the probe read the journal.
		return policy.CanonicalProvider(v.Target.Provider) != "agy" || observationStamp(s.limits["agy"]).After(observationStamp(v))
	})
	s.observeUsage(rows, false)
	return len(rows) > 0
}

func (p *agyProbe) close() {
	if p.cancel != nil {
		p.cancel()
	}
	p.worker.Wait()
}

func agyQuotaOutdated(v usecase.Observation, now time.Time) bool {
	return !now.Before(v.LimitsAt.Add(agyProbeInterval)) || slices.ContainsFunc(v.Usage.Limits, func(q agent.Quota) bool {
		return q.ResetsAt != nil && !q.ResetsAt.After(now)
	})
}

func (s statusSummary) limitSummaries(now time.Time) [3]providerLimitSummary {
	var out [3]providerLimitSummary
	for i, p := range statusBarLimitProviders {
		obs, ok := s.limits[p]
		out[i] = summarizeProviderLimit(p, obs, ok, now)
	}
	return out
}

func summarizeProviderLimit(provider string, obs usecase.Observation, hasObs bool, now time.Time) providerLimitSummary {
	if !hasObs {
		return providerLimitSummary{provider: provider, state: limitUnknown}
	}

	var providerPauseUntil, modelPauseUntil time.Time
	for _, pause := range obs.Pauses {
		if !now.Before(pause.Until) {
			continue
		}
		if pause.Inferred {
			if pause.Until.After(modelPauseUntil) {
				modelPauseUntil = pause.Until
			}
		} else if pause.Until.After(providerPauseUntil) {
			providerPauseUntil = pause.Until
		}
	}

	accountRecovered := obs.AccountAt.After(obs.LimitsAt) && obs.Allowed != nil && *obs.Allowed

	var active []agent.Quota
	var exhausted []agent.Quota
	hadExpired := false
	for _, q := range obs.Usage.Limits {
		if math.IsNaN(q.UsedPercent) || q.UsedPercent < 0 {
			continue
		}
		if q.ResetsAt != nil && !q.ResetsAt.After(now) {
			hadExpired = true
			continue
		}
		if q.ResetsAt == nil && q.UsedPercent >= 100 && !obs.LimitsAt.IsZero() && !now.Before(obs.LimitsAt.Add(5*time.Minute)) {
			hadExpired = true
			continue
		}
		if q.UsedPercent >= 100 {
			if accountRecovered {
				hadExpired = true
				continue
			}
			exhausted = append(exhausted, q)
			continue
		}
		active = append(active, q)
	}

	if !providerPauseUntil.IsZero() {
		resetsIn := max(providerPauseUntil.Sub(now), exhaustedResetDuration(exhausted, now))
		return providerLimitSummary{
			provider: provider,
			state:    limitReached,
			resetsIn: resetsIn,
		}
	}

	if obs.Allowed != nil && !*obs.Allowed && !obs.AccountAt.Before(obs.LimitsAt) {
		if obs.AccountAt.IsZero() || now.Before(obs.AccountAt.Add(5*time.Minute)) {
			return providerLimitSummary{
				provider: provider,
				state:    limitReached,
				resetsIn: exhaustedResetDuration(exhausted, now),
			}
		}
		hadExpired = true
	}

	if stop, until := obs.ActiveStop(now); stop != nil {
		var wait time.Duration
		if !until.IsZero() {
			wait = until.Sub(now)
		}
		if len(stop.Windows) == 0 {
			wait = max(wait, exhaustedResetDuration(exhausted, now))
		}
		return providerLimitSummary{provider: provider, state: limitReached, resetsIn: wait}
	} else if l := obs.Usage.Limit; l != nil && l.Kind != agent.SessionBudget {
		hadExpired = true
	}

	if len(exhausted) > 0 && len(active) == 0 {
		win5h, win7d := extractWindowRemains(exhausted, now)
		return providerLimitSummary{
			provider: provider,
			state:    limitReached,
			win5h:    win5h,
			win7d:    win7d,
			resetsIn: exhaustedResetDuration(exhausted, now),
		}
	}

	if len(active) > 0 || len(exhausted) > 0 {
		combined := make([]agent.Quota, 0, len(active)+len(exhausted))
		combined = append(combined, active...)
		combined = append(combined, exhausted...)
		win5h, win7d := extractWindowRemains(combined, now)
		best := tightestQuota(combined)
		used := min(100, max(0, best.UsedPercent))
		state := limitActive
		resetsIn := exhaustedResetDuration(exhausted, now)
		if len(exhausted) > 0 && win5h == nil && win7d == nil {
			state = limitReached
		} else if len(exhausted) == 0 && best.ResetsAt != nil {
			resetsIn = best.ResetsAt.Sub(now)
		}
		return providerLimitSummary{
			provider:  provider,
			state:     state,
			usedPct:   used,
			leftPct:   max(0, 100-used),
			windowTag: shortWindowTag(best.Name),
			win5h:     win5h,
			win7d:     win7d,
			resetsIn:  resetsIn,
			hasPaused: !modelPauseUntil.IsZero(),
		}
	}

	if !modelPauseUntil.IsZero() {
		return providerLimitSummary{
			provider: provider,
			state:    limitPaused,
			resetsIn: modelPauseUntil.Sub(now),
		}
	}

	accountFreshOverExpired := !hadExpired || (obs.AccountAt.After(obs.LimitsAt) &&
		(obs.Usage.Limit == nil || obs.Usage.Limit.Kind == agent.SessionBudget || obs.AccountAt.After(obs.Ended)))
	if obs.Allowed != nil && *obs.Allowed && accountFreshOverExpired {
		return providerLimitSummary{provider: provider, state: limitOK}
	}

	if hadExpired {
		return providerLimitSummary{provider: provider, state: limitStale}
	}

	return providerLimitSummary{provider: provider, state: limitUnknown}
}

func exhaustedResetDuration(windows []agent.Quota, now time.Time) time.Duration {
	if len(windows) == 0 {
		return 0
	}
	var latest time.Time
	for _, w := range windows {
		if w.ResetsAt == nil || !w.ResetsAt.After(now) {
			return 0
		}
		if w.ResetsAt.After(latest) {
			latest = *w.ResetsAt
		}
	}
	return latest.Sub(now)
}

func tightestQuota(windows []agent.Quota) agent.Quota {
	best := windows[0]
	for _, q := range windows[1:] {
		if q.UsedPercent > best.UsedPercent {
			best = q
			continue
		}
		if q.UsedPercent < best.UsedPercent {
			continue
		}
		if q.ResetsAt != nil && (best.ResetsAt == nil || q.ResetsAt.Before(*best.ResetsAt)) {
			best = q
			continue
		}
		if (q.ResetsAt == nil) == (best.ResetsAt == nil) && (q.ResetsAt == nil || q.ResetsAt.Equal(*best.ResetsAt)) && q.Name < best.Name {
			best = q
		}
	}
	return best
}

func extractWindowRemains(windows []agent.Quota, now time.Time) (win5h, win7d *windowRemain) {
	var q5h, q7d []agent.Quota
	for _, q := range windows {
		switch shortWindowTag(q.Name) {
		case "5h":
			q5h = append(q5h, q)
		case "7d":
			q7d = append(q7d, q)
		}
	}
	makeRemain := func(qs []agent.Quota) *windowRemain {
		if len(qs) == 0 {
			return nil
		}
		best := tightestQuota(qs)
		used := min(100, max(0, best.UsedPercent))
		var resetsIn time.Duration
		if best.ResetsAt != nil && best.ResetsAt.After(now) {
			resetsIn = best.ResetsAt.Sub(now)
		}
		return &windowRemain{
			usedPct:   used,
			leftPct:   max(0, 100-used),
			exhausted: used >= 100,
			resetsIn:  resetsIn,
		}
	}
	return makeRemain(q5h), makeRemain(q7d)
}

func shortWindowTag(name string) string {
	low := strings.ToLower(strings.TrimSpace(name))
	if _, after, ok := strings.Cut(low, "/"); ok {
		low = after
	}
	switch {
	case low == "five_hour" || low == "5_hour" || low == "5h" || low == "5hr" || low == "300min" || strings.HasSuffix(low, "-5h") || strings.HasSuffix(low, "_5h"):
		return "5h"
	case low == "seven_day" || strings.HasPrefix(low, "seven_day_") || low == "7_day" || low == "weekly" || low == "7d" || low == "10080min" || strings.HasSuffix(low, "-weekly") || strings.HasSuffix(low, "-7d") || strings.HasSuffix(low, "_7d"):
		return "7d"
	default:
		return ""
	}
}

func formatLeftPercent(left float64) string {
	if left <= 0 {
		return "0%"
	}
	pct := int(math.Round(min(100, left)))
	if pct == 0 {
		return "<1%"
	}
	return fmt.Sprintf("%d%%", pct)
}

func formatLimitDuration(d time.Duration) string {
	if d <= 0 {
		return ""
	}
	if d < time.Minute {
		return "<1m"
	}
	mins := int(math.Ceil(d.Minutes()))
	if mins < 60 {
		return fmt.Sprintf("%dm", mins)
	}
	hours := mins / 60
	remMins := mins % 60
	if hours < 24 {
		if remMins > 0 {
			return fmt.Sprintf("%dh%02dm", hours, remMins)
		}
		return fmt.Sprintf("%dh", hours)
	}
	days := hours / 24
	remHours := hours % 24
	if remMins > 0 {
		return fmt.Sprintf("%dd%02dh%02dm", days, remHours, remMins)
	}
	if remHours > 0 {
		return fmt.Sprintf("%dd%02dh", days, remHours)
	}
	return fmt.Sprintf("%dd", days)
}

type limitDensity uint8

const (
	limitFull      limitDensity = iota
	limitCountdown              // no prefix
	limitNearest                // reset of the tightest window only
	limitBrief                  // percentages with one countdown, without window labels
	limitNoReset
	limitCompact
	limitTiny
)

func shortProviderName(p string) string {
	switch p {
	case "claude":
		return "cl"
	case "codex":
		return "cx"
	default:
		return p
	}
}

func styleProviderLabel(st style, provider, label string) string {
	if !st.on {
		return label
	}
	switch provider {
	case "codex":
		return st.yellow(label)
	case "claude":
		return st.magenta(label)
	default:
		return st.cyan(label)
	}
}

func paintRemain(st style, used float64, hasPaused bool) func(string) string {
	switch {
	case used >= 90:
		return st.red
	case used >= 70 || hasPaused:
		return st.yellow
	default:
		return st.green
	}
}

func resetCountdown(st style, d time.Duration) string {
	if d <= 0 {
		return ""
	}
	return st.dim("(" + formatLimitDuration(d) + ")")
}

func formatWindowRemain(st style, tag string, w *windowRemain, density limitDensity, hasPaused bool) string {
	pct := formatLeftPercent(w.leftPct)
	paint := paintRemain(st, w.usedPct, hasPaused)
	switch {
	case density <= limitNearest || density == limitNoReset:
		return st.dim(tag+" ") + paint(pct)
	case density == limitCompact || density == limitBrief:
		return paint(pct)
	default:
		return paint(strings.TrimSuffix(pct, "%"))
	}
}

// tightestReset selects the window whose reset matters most. When both are
// equally used, the provider is not fully available until the later reset.
func tightestReset(windows ...*windowRemain) *windowRemain {
	var best *windowRemain
	for _, w := range windows {
		if w == nil || w.resetsIn <= 0 {
			continue
		}
		if best == nil || w.usedPct > best.usedPct || w.usedPct == best.usedPct && w.resetsIn > best.resetsIn {
			best = w
		}
	}
	return best
}

func renderWindowPair(st style, item providerLimitSummary, density limitDensity) string {
	var parts []string
	nearest := tightestReset(item.win5h, item.win7d)
	add := func(tag string, w *windowRemain) {
		if w == nil {
			return
		}
		out := formatWindowRemain(st, tag, w, density, item.hasPaused)
		if density <= limitCountdown || density <= limitBrief && w == nearest {
			out += resetCountdown(st, w.resetsIn)
		}
		parts = append(parts, out)
	}
	add("5h", item.win5h)
	add("7d", item.win7d)
	sep := " "
	if density >= limitCompact || density == limitBrief {
		sep = st.dim("/")
	}
	val := strings.Join(parts, sep)
	if density <= limitNearest && item.hasPaused {
		val += " " + st.yellow("(paused)")
	}
	return val
}

func renderLimitItem(st style, item providerLimitSummary, density limitDensity) string {
	name := item.provider
	sep := " "
	if density == limitTiny {
		name = shortProviderName(item.provider)
		sep = st.dim(":")
	}
	head := styleProviderLabel(st, item.provider, name) + sep

	var val string
	switch item.state {
	case limitActive:
		if item.win5h != nil || item.win7d != nil {
			val = renderWindowPair(st, item, density)
		} else {
			pct := formatLeftPercent(item.leftPct)
			paint := paintRemain(st, item.usedPct, item.hasPaused)
			if density <= limitNoReset {
				val = paint(pct + " left")
			} else {
				val = paint(pct)
			}
			if density <= limitBrief && item.resetsIn > 0 {
				val += " " + resetCountdown(st, item.resetsIn)
			}
			if density <= limitNearest && item.hasPaused {
				val += " " + st.yellow("(paused)")
			}
		}
	case limitReached:
		if item.win5h != nil || item.win7d != nil {
			val = renderWindowPair(st, item, density)
		} else {
			val = st.red("limit")
			if density <= limitBrief && item.resetsIn > 0 {
				val += " " + resetCountdown(st, item.resetsIn)
			}
		}
	case limitPaused:
		val = st.yellow("paused")
		if density <= limitBrief && item.resetsIn > 0 {
			val += " " + resetCountdown(st, item.resetsIn)
		}
	case limitStale:
		val = st.yellow("stale")
	case limitOK:
		val = st.green("ok")
	default:
		val = st.dim("--")
	}
	return head + val
}

func formatLimitsRow(st style, items [3]providerLimitSummary, width int) string {
	var last string
	for _, density := range []limitDensity{limitFull, limitCountdown, limitNearest, limitBrief, limitNoReset, limitCompact, limitTiny} {
		var parts [3]string
		for i, item := range items {
			parts[i] = renderLimitItem(st, item, density)
		}
		sep := st.dim(" · ")
		prefix := ""
		switch density {
		case limitFull:
			prefix = st.dim("limits  ")
		case limitTiny:
			sep = " "
		}
		line := prefix + parts[0] + sep + parts[1] + sep + parts[2]
		if lineinput.VisibleWidth(line) <= width {
			if density == limitFull && items[0].state == limitUnknown && items[1].state == limitUnknown && items[2].state == limitUnknown {
				hint := "  /usage --refresh --all"
				if lineinput.VisibleWidth(line)+len(hint) <= width {
					return line + st.dim(hint)
				}
			}
			return line
		}
		last = line
	}
	return truncateANSI(last, width)
}
