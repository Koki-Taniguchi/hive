package terminal

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/models"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

type orchestratorState struct {
	enabled         bool
	loaded          bool
	mode            string
	roles           []domain.RoleSpec
	customRoles     map[string]bool
	lastRole        string
	quota           quotaState
	lastQuotaNotice string
}

func newOrchestratorState(roles []domain.RoleSpec, enabled bool) orchestratorState {
	return orchestratorState{enabled: enabled, mode: domain.OrchSupervisor, roles: slices.Clone(roles)}
}

func (o *orchestratorState) load(cfg domain.Settings, dir string) {
	o.roles = cfg.Team(dir)
	o.customRoles = make(map[string]bool)
	for _, r := range o.roles {
		if cfg.HasRoleOverride(dir, r.ID) {
			o.customRoles[r.ID] = true
		}
	}
	o.loaded = true
}

func (o *orchestratorState) markCustomRole(roleID string) {
	if o.customRoles == nil {
		o.customRoles = make(map[string]bool)
	}
	o.customRoles[roleID] = true
}

func (o *orchestratorState) setRole(roleID string, spec domain.MemberSpec) bool {
	for i := range o.roles {
		if o.roles[i].ID == roleID {
			o.roles[i].Primary = spec
			return true
		}
	}
	return false
}

// quotaState knows which models the measured limits block. The extra entries,
// "provider" or "provider/model", stopped during this turn.
type quotaState struct {
	obs   []usecase.Observation
	now   time.Time
	extra map[string]bool
}

func (q quotaState) blockInfo(m domain.MemberSpec) (bool, time.Time) {
	p := policy.CanonicalProvider(m.Provider)
	model, _ := domain.ModelEffort(p, m.Model, "")
	blocked := q.extra[p] || q.extra[p+"/"+model] || q.extra[p+"/"+m.Model]
	var resetAt time.Time
	for _, obs := range q.obs {
		if policy.CanonicalProvider(obs.Target.Provider) != p {
			continue
		}
		if _, until, b := obs.BlockedFor(m.Model, q.now); b {
			blocked = true
			if until.After(resetAt) {
				resetAt = until
			}
		}
	}
	return blocked, resetAt
}

func (q quotaState) skips(m domain.MemberSpec) bool {
	blocked, _ := q.blockInfo(m)
	return blocked
}

func (q *quotaState) blockProvider(provider string) {
	if q.extra == nil {
		q.extra = map[string]bool{}
	}
	q.extra[policy.CanonicalProvider(provider)] = true
}

func (q quotaState) pickMember(role domain.RoleSpec, cfg domain.Settings, dir string) (domain.MemberSpec, string) {
	candidates := append([]domain.MemberSpec{role.Primary}, role.Fallback...)
	for i, m := range candidates {
		if q.skips(m) || cfg.Choose(dir, policy.CanonicalProvider(m.Provider)).Disabled {
			continue
		}
		if i == 0 {
			return m, ""
		}
		if q.skips(role.Primary) {
			return m, fmt.Sprintf("fallback from %s (quota)", field(shortTarget(role.Primary.Target())))
		}
		return m, fmt.Sprintf("fallback from %s", field(role.Primary.Provider))
	}
	return role.Primary, ""
}

// Select the same available models for both the prompt and the tool schema.
// Never mutate the configured team, including its shared fallback slices.
func (q quotaState) rosterNotice(roles []domain.RoleSpec, d *dialogue, cfg domain.Settings, roleID string) (targets, guide, notice, noticeKey string) {
	type roleFallback struct {
		roleID      string
		replacement string
	}
	type replacedGroup struct {
		target  string
		resetAt time.Time
		roles   []roleFallback
	}
	var available []domain.RoleSpec
	var replaced []replacedGroup
	groupIdx := map[string]int{}
	for _, role := range roles {
		if domain.IsInternalRole(role.ID) {
			continue
		}
		var members []domain.MemberSpec
		for _, m := range append([]domain.MemberSpec{role.Primary}, role.Fallback...) {
			if !q.skips(m) && !cfg.Choose(d.dir, policy.CanonicalProvider(m.Provider)).Disabled {
				members = append(members, m)
			}
		}
		primaryDisabled := cfg.Choose(d.dir, policy.CanonicalProvider(role.Primary.Provider)).Disabled
		if primaryBlocked, resetAt := q.blockInfo(role.Primary); !primaryDisabled && primaryBlocked {
			key := field(shortTarget(role.Primary.Target()))
			idx, ok := groupIdx[key]
			if !ok {
				idx = len(replaced)
				groupIdx[key] = idx
				replaced = append(replaced, replacedGroup{target: key})
			}
			if resetAt.After(replaced[idx].resetAt) {
				replaced[idx].resetAt = resetAt
			}
			replacement := ""
			if len(members) > 0 {
				replacement = field(shortTarget(members[0].Target()))
			}
			replaced[idx].roles = append(replaced[idx].roles, roleFallback{roleID: role.ID, replacement: replacement})
		}
		if len(members) > 0 {
			role.Primary, role.Fallback = members[0], members[1:]
			available = append(available, role)
		}
	}
	if len(replaced) > 0 {
		var parts, keyParts []string
		for _, g := range replaced {
			reason := "quota"
			if !g.resetAt.IsZero() && g.resetAt.After(q.now) {
				reason = "quota, resets in " + formatLimitDuration(g.resetAt.Sub(q.now))
			}
			type repGroup struct {
				replacement string
				roleIDs     []string
			}
			var rgs []repGroup
			rgIdx := map[string]int{}
			for _, rf := range g.roles {
				idx, ok := rgIdx[rf.replacement]
				if !ok {
					idx = len(rgs)
					rgIdx[rf.replacement] = idx
					rgs = append(rgs, repGroup{replacement: rf.replacement})
				}
				rgs[idx].roleIDs = append(rgs[idx].roleIDs, rf.roleID)
			}
			var clauses, keyClauses []string
			for _, rg := range rgs {
				names := strings.Join(rg.roleIDs, ", ")
				switch {
				case rg.replacement == "":
					clauses = append(clauses, names+" dropped")
				case len(rg.roleIDs) == 1:
					clauses = append(clauses, names+" uses "+rg.replacement)
				default:
					clauses = append(clauses, names+" use "+rg.replacement)
				}
				keyClauses = append(keyClauses, names+"->"+rg.replacement)
			}
			parts = append(parts, fmt.Sprintf("%s unavailable (%s), %s", g.target, reason, strings.Join(clauses, ", ")))
			keyParts = append(keyParts, g.target+"|"+strings.Join(keyClauses, ","))
		}
		notice = strings.Join(parts, " · ")
		noticeKey = strings.Join(keyParts, " | ")
	}
	if len(available) == 0 {
		return "", "", notice, noticeKey
	}
	targets, guide = domain.DelegationRoster(available, domain.MemberSpec{Provider: d.provider, Model: d.model, Effort: d.effort}, roleID)
	return targets, guide, notice, noticeKey
}

func (c Client) loadQuota(ctx context.Context) quotaState {
	out := quotaState{now: c.currentTime()}
	if c.API == nil {
		return out
	}
	r, err := c.API.Call(ctx, host.Request{Op: host.Usage, CurrentProfiles: true}, host.Events{})
	if err != nil {
		return out
	}
	out.obs = r.Usage
	return out
}

// forPlan keeps the members whose CLI has a plan mode. A plan must not change
// anything, so it never runs as a normal turn on another CLI instead.
func (c Client) forPlan(role domain.RoleSpec) domain.RoleSpec {
	var members []domain.MemberSpec
	for _, m := range append([]domain.MemberSpec{role.Primary}, role.Fallback...) {
		if c.supportsPlan(policy.CanonicalProvider(m.Provider)) {
			members = append(members, m)
		}
	}
	if len(members) > 0 {
		role.Primary, role.Fallback = members[0], members[1:]
	}
	return role
}

// Keep explicit /effort and --effort separate from the last routed role.
// An unsupported override must not make an otherwise available fallback fail.
func (c Client) routedMember(m domain.MemberSpec, override policy.Effort) domain.MemberSpec {
	if override != "" {
		if c.supportsEffort(policy.CanonicalProvider(m.Provider), m.Model, override) {
			m.Effort = override
		} else {
			fmt.Fprintf(c.Err, "Effort %s unavailable for %s. Using role effort %s.\n", override, field(m.Target()), m.Effort.Name())
		}
	}
	return m
}

// routeOrchestrated selects the best specialist role/model/effort for a turn
// and populates autonomous delegation targets when orchestration mode is on.
func (c Client) routeOrchestrated(ctx context.Context, d *dialogue, orch *orchestratorState, prompt string) (role domain.RoleSpec, targets, guide string) {
	if !orch.enabled || len(orch.roles) == 0 {
		return domain.RoleSpec{}, "", ""
	}
	role, reason := domain.RouteRoleWithMode(orch.roles, prompt, d.access.plan, orch.lastRole, d.id != "", orch.mode)
	if !role.Primary.Valid() {
		role = orch.roles[0]
	}
	if d.access.plan {
		role = c.forPlan(role)
	}
	roleID := role.ID
	orch.quota = c.loadQuota(ctx)
	cfg := c.settings(false)
	chosen, note := orch.quota.pickMember(role, cfg, d.dir)
	chosen = c.routedMember(chosen, d.effortOverride)
	d.provider = policy.CanonicalProvider(chosen.Provider)
	d.model = chosen.Model
	d.effort = chosen.Effort
	orch.lastRole = roleID

	st := c.style()
	chosenLabel := shortTarget(chosen.Target())
	if chosen.Effort != "" {
		chosenLabel += " (" + string(chosen.Effort) + ")"
	}
	summary := fmt.Sprintf("→ %s  %s (%s)", st.provider(chosenLabel), st.cyan(roleID), reason)
	if note != "" {
		summary += " · " + st.yellow(note)
	}
	fmt.Fprintln(c.Err, st.dim(summary))

	if d.access.plan {
		return role, "", ""
	}
	var notice, noticeKey string
	targets, guide, notice, noticeKey = orch.quota.rosterNotice(orch.roles, d, cfg, role.ID)
	if notice != "" && noticeKey != orch.lastQuotaNotice {
		fmt.Fprintln(c.Err, st.dim(notice))
	}
	orch.lastQuotaNotice = noticeKey
	return role, targets, guide
}

func shouldFallback(r host.Response, err error) bool {
	if err != nil {
		if errors.Is(err, agent.ErrNotInstalled) || errors.Is(err, usecase.ErrProviderDisabled) {
			return true
		}
		if _, ok := errors.AsType[*agent.StopLimit](err); ok {
			return true
		}
		msg := err.Error()
		return strings.Contains(msg, agent.ErrNotInstalled.Error()) || strings.Contains(msg, usecase.ErrProviderDisabled.Error())
	}
	return r.Outcome != nil && r.Outcome.Turn.Reply.Usage.Limit != nil && r.Outcome.Turn.Status != domain.Completed
}

// sendWithFallback submits an orchestrated turn and, when the selected CLI is
// unavailable or stops on a rate/usage limit, automatically retries with the
// role's next configured fallback candidate.
func (c Client) sendWithFallback(ctx context.Context, d *dialogue, orch *orchestratorState, role domain.RoleSpec, base host.Request, opts submissionOptions, events *host.Events) (host.Response, error) {
	if orch.quota.skips(domain.MemberSpec{Provider: d.provider, Model: d.model}) {
		return host.Response{}, errors.New("all available models for this role are limited. Check /usage --refresh --all")
	}
	tried := map[string]bool{}
	attempt := func() (host.Response, error) {
		tried[d.provider+"/"+d.model] = true
		q := base
		if err := d.prepareSubmission(&q, opts); err != nil {
			return host.Response{}, err
		}
		return c.call(ctx, q, false, events)
	}
	r, err := attempt()
	if !shouldFallback(r, err) || ctx.Err() != nil {
		return r, err
	}
	cfg := c.settings(false)
	st := c.style()
	candidates := append([]domain.MemberSpec{role.Primary}, role.Fallback...)
	for _, m := range candidates {
		orch.quota.blockProvider(d.provider)
		p := policy.CanonicalProvider(m.Provider)
		if tried[p+"/"+m.Model] || orch.quota.skips(m) || cfg.Choose(d.dir, p).Disabled {
			continue
		}
		prev := d.provider
		m = c.routedMember(m, d.effortOverride)
		d.provider, d.model, d.effort = p, m.Model, m.Effort
		if base.Submit.Delegate && !d.access.plan {
			base.Submit.DelegateTargets, base.Submit.TeamGuide, _, _ = orch.quota.rosterNotice(orch.roles, d, cfg, role.ID)
		}
		fmt.Fprintln(c.Err, st.yellow(fmt.Sprintf("↻ %s unavailable/limited, falling back to %s", field(prev), m.String())))
		opts.key = newID()
		r, err = attempt()
		if !shouldFallback(r, err) || ctx.Err() != nil {
			return r, err
		}
	}
	return r, err
}

func parseMemberSpec(spec string, effortArg string) (domain.MemberSpec, error) {
	p, m, hasModel := strings.Cut(spec, "/")
	p = policy.CanonicalProvider(p)
	if !knownProvider(p) {
		return domain.MemberSpec{}, fmt.Errorf("unknown provider %q (use codex / claude / agy / pi)", p)
	}
	if hasModel && (m == "" || !models.ValidID(m)) {
		return domain.MemberSpec{}, fmt.Errorf("invalid model ID %q", m)
	}
	if m == models.Default {
		m = ""
	}
	eff := policy.Effort(effortArg)
	if err := eff.ValidateFor(p); err != nil {
		return domain.MemberSpec{}, err
	}
	m, eff = domain.ModelEffort(p, m, eff)
	return domain.MemberSpec{Provider: p, Model: m, Effort: eff}, nil
}

func (c Client) handleEffort(d *dialogue, arg string, ctx context.Context, in lineReader) {
	st := c.style()
	if arg == "" {
		var choices []overlayChoice
		var names []string
		for _, o := range c.effortOptions(d.provider, d.model) {
			choices = append(choices, overlayChoice{label: o.value, desc: o.desc})
			names = append(names, o.value)
		}
		idx, handled := c.chooseOverlay(ctx, c.Out, in, fmt.Sprintf("Select reasoning effort (current: %s)", d.effort.Name()), choices)
		if !handled {
			fmt.Fprintf(c.Out, "Current effort  %s\n/effort %s\n", field(d.effort.Name()), strings.Join(names, " | "))
			return
		}
		if idx < 0 {
			return
		}
		arg = choices[idx].label
	}
	if arg == "default" {
		d.effort, d.effortOverride = policy.EffortNone, policy.EffortNone
		fmt.Fprintln(c.Out, st.green("Cleared effort override"))
		return
	}
	eff := policy.Effort(arg)
	if err := eff.Validate(); err != nil {
		fmt.Fprintln(c.Err, st.red(Safe(err.Error())))
		return
	}
	if !c.supportsEffort(d.provider, d.model, eff) {
		fmt.Fprintf(c.Err, "Effort %s unavailable for %s. Check /model --refresh %s.\n", eff, field(d.provider+"/"+d.model), field(d.provider))
		return
	}
	d.effort, d.effortOverride = eff, eff
	fmt.Fprintln(c.Out, st.green("Set effort to "+string(eff)))
}

func (c Client) handleOrch(orch *orchestratorState, d *dialogue, arg string) {
	st := c.style()
	sub, rest := split(arg)
	switch sub {
	case "":
		orch.enabled = !orch.enabled
	case "on":
		orch.enabled = true
	case "off":
		orch.enabled = false
	case "mode":
		switch strings.TrimSpace(rest) {
		case domain.OrchSupervisor, domain.OrchDirect:
			orch.mode = strings.TrimSpace(rest)
			orch.enabled = true
			if !orch.loaded {
				orch.load(c.settings(false), d.dir)
			}
			fmt.Fprintf(c.Out, "%s\n", st.green("✦ Orchestration mode set to "+orch.mode))
			return
		default:
			fmt.Fprintln(c.Err, "/orch mode supervisor|direct")
			return
		}
	default:
		fmt.Fprintln(c.Err, "/orch [on|off|mode supervisor|direct]")
		return
	}
	if orch.enabled {
		if !orch.loaded {
			orch.load(c.settings(false), d.dir)
		}
		if orch.mode == "" {
			orch.mode = domain.OrchSupervisor
		}
		fmt.Fprintln(c.Out, st.green("✦ Orchestration enabled ("+orch.mode+" mode + autonomous delegation)"))
		return
	}
	fmt.Fprintln(c.Out, st.dim("Orchestration disabled (pinned to "+d.provider+")"))
}

func (c Client) handleTeam(ctx context.Context, orch *orchestratorState, d *dialogue, arg string) {
	if !orch.loaded {
		orch.load(c.settings(false), d.dir)
	}
	st := c.style()
	action, rest := split(arg)
	switch action {
	case "", "list":
		if rest != "" {
			fmt.Fprintln(c.Err, "/team [list | set <role> <provider[/model]> [effort] | use <role> | reset]")
			return
		}
		if c.modelWatch != nil {
			c.modelWatch.Request("")
		}
		state := "OFF"
		if orch.enabled {
			state = "ON"
		}
		fmt.Fprintf(c.Out, "%s  orchestration %s\n", st.boldCyan("✦ Team Roster"), st.cyan(state))
		for _, r := range orch.roles {
			var fbs []string
			for _, fb := range r.Fallback {
				fbs = append(fbs, fb.String())
			}
			fbText := ""
			if len(fbs) > 0 {
				fbText = "  " + st.dim("fallback: "+strings.Join(fbs, " → "))
			}
			fmt.Fprintf(c.Out, "  %-13s %s  %s%s\n", st.bold(r.ID), st.provider(r.Primary.String()), st.dim(r.Label), fbText)
		}
		fmt.Fprintln(c.Out, st.dim("/orch on to auto-route  ·  /team set coding claude/opus xhigh to save  ·  /team use writer to switch"))
	case "set":
		fields := strings.Fields(rest)
		if len(fields) < 2 || len(fields) > 3 {
			fmt.Fprintln(c.Err, "/team set <role> <provider[/model]> [effort]")
			return
		}
		eff := ""
		if len(fields) == 3 {
			eff = fields[2]
		}
		spec, err := parseMemberSpec(fields[1], eff)
		if err != nil {
			fmt.Fprintln(c.Err, st.red(Safe(err.Error())))
			return
		}
		if c.modelWatch != nil {
			c.modelWatch.Request(spec.Provider)
		}
		if spec.Effort != "" && !c.supportsEffort(spec.Provider, spec.Model, spec.Effort) {
			fmt.Fprintf(c.Err, "Effort %s unavailable for %s. Check /model --refresh %s.\n", spec.Effort, field(spec.Target()), spec.Provider)
			return
		}
		prevOrch, hadOrch := domain.RoleByID(orch.roles, "orchestrator")
		if !orch.setRole(fields[0], spec) {
			fmt.Fprintf(c.Err, "Unknown role %q. Run /team to list roles\n", field(fields[0]))
			return
		}
		orch.markCustomRole(fields[0])
		if fields[0] == "orchestrator" && hadOrch {
			for _, helperID := range []string{"compactor", "planner"} {
				if orch.customRoles[helperID] {
					continue
				}
				if helper, ok := domain.RoleByID(orch.roles, helperID); ok && helper.Primary == prevOrch.Primary {
					orch.setRole(helperID, spec)
				}
			}
		}
		saved := ""
		if c.SaveRole != nil {
			if err := c.SaveRole(ctx, fields[0], &spec); err != nil {
				fmt.Fprintln(c.Err, st.yellow("Failed to save settings: "+Safe(err.Error())))
			} else {
				saved = " " + st.dim("(saved)")
			}
		}
		fmt.Fprintf(c.Out, "Updated %s → %s%s\n", st.bold(fields[0]), st.provider(spec.String()), saved)
	case "use":
		role, ok := domain.RoleByID(orch.roles, rest)
		if !ok {
			fmt.Fprintf(c.Err, "Unknown role %q. Run /team to list roles\n", field(rest))
			return
		}
		next := *d
		next.effort, next.effortOverride = "", ""
		if ok, _ := c.chooseModel(ctx, &next, role.Primary.Target(), nil); !ok {
			return
		}
		next.effort = role.Primary.Effort
		*d = next
		if orch.enabled {
			orch.enabled = false
			fmt.Fprintln(c.Err, st.dim("Pinned model; orchestration paused (/orch on to resume)"))
		}
		orch.lastRole = role.ID
		fmt.Fprintf(c.Out, "Switched target to %s (%s)\n", st.provider(role.Primary.String()), role.ID)
	case "reset":
		if rest != "" {
			fmt.Fprintln(c.Err, "/team reset takes no arguments")
			return
		}
		orch.roles = domain.DefaultTeam()
		orch.customRoles = nil
		if c.SaveRole != nil {
			if err := c.SaveRole(ctx, "", nil); err != nil {
				fmt.Fprintln(c.Err, st.yellow("Failed to reset settings: "+Safe(err.Error())))
			}
		}
		fmt.Fprintln(c.Out, st.green("Reset team roster to defaults"))
	default:
		fmt.Fprintln(c.Err, "/team [list | set <role> <provider[/model]> [effort] | use <role> | reset]")
	}
}
