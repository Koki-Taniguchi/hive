package terminal

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/models"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

type orchestratorState struct {
	enabled  bool
	loaded   bool
	roles    []domain.RoleSpec
	lastRole string
}

func newOrchestratorState(roles []domain.RoleSpec, enabled bool) orchestratorState {
	return orchestratorState{enabled: enabled, roles: slices.Clone(roles)}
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

// pickMember selects the primary member for roleID, or falls back when a
// provider is near/at quota exhaustion (used >= 95%) or explicitly disabled.
func (c Client) pickMember(ctx context.Context, role domain.RoleSpec, dir string) (domain.MemberSpec, string) {
	saturated := c.saturatedProviders(ctx)
	cfg := c.settings(false)
	candidates := append([]domain.MemberSpec{role.Primary}, role.Fallback...)
	for i, m := range candidates {
		p := policy.CanonicalProvider(m.Provider)
		if cfg.Choose(dir, p).Disabled {
			continue
		}
		if saturated[p] {
			continue
		}
		if i == 0 {
			return m, ""
		}
		return m, fmt.Sprintf("%s を回避してフォールバック", field(role.Primary.Provider))
	}
	return role.Primary, ""
}

func (c Client) saturatedProviders(ctx context.Context) map[string]bool {
	out := map[string]bool{}
	if c.API == nil {
		return out
	}
	r, err := c.API.Call(ctx, host.Request{Op: host.Usage}, host.Events{})
	if err != nil {
		return out
	}
	for _, obs := range r.Usage {
		p := policy.CanonicalProvider(obs.Target.Provider)
		if obs.Usage.Limit != nil {
			out[p] = true
			continue
		}
		for _, q := range obs.Usage.Limits {
			if q.UsedPercent >= 95 {
				out[p] = true
				break
			}
		}
	}
	return out
}

// routeOrchestrated selects the best specialist role/model/effort for a turn
// and populates autonomous delegation targets when orchestration mode is on.
func (c Client) routeOrchestrated(ctx context.Context, d *dialogue, orch *orchestratorState, prompt string) (role domain.RoleSpec, targets, guide string) {
	if !orch.enabled || len(orch.roles) == 0 {
		return domain.RoleSpec{}, "", ""
	}
	roleID, reason := domain.ClassifyRole(prompt, d.access.plan)
	role, ok := domain.RoleByID(orch.roles, roleID)
	if !ok {
		role = orch.roles[0]
		roleID = role.ID
	}
	chosen, note := c.pickMember(ctx, role, d.dir)
	d.provider = policy.CanonicalProvider(chosen.Provider)
	d.model = chosen.Model
	d.effort = chosen.Effort
	if d.access.plan && !c.supportsPlan(d.provider) {
		d.access.plan = false
	}
	orch.lastRole = roleID

	st := c.style()
	summary := fmt.Sprintf("→ %s  %s (%s)", st.provider(chosen.String()), st.cyan(roleID), reason)
	if note != "" {
		summary += " · " + st.yellow(note)
	}
	fmt.Fprintln(c.Err, st.dim(summary))

	if d.access.plan {
		return role, "", ""
	}
	targets, guide = domain.DelegationRoster(orch.roles, d.provider, d.model)
	return role, targets, guide
}

func shouldFallback(r host.Response, err error) bool {
	if err != nil {
		if errors.Is(err, agent.ErrNotInstalled) || errors.Is(err, usecase.ErrProviderDisabled) {
			return true
		}
		var lim *agent.StopLimit
		if errors.As(err, &lim) {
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
		p := policy.CanonicalProvider(m.Provider)
		if tried[p+"/"+m.Model] || cfg.Choose(d.dir, p).Disabled {
			continue
		}
		prev := d.provider
		d.provider, d.model, d.effort = p, m.Model, m.Effort
		if d.access.plan && !c.supportsPlan(d.provider) {
			d.access.plan = false
		}
		if base.Submit.Delegate && !d.access.plan {
			base.Submit.DelegateTargets, base.Submit.TeamGuide = domain.DelegationRoster(orch.roles, d.provider, d.model)
		}
		fmt.Fprintln(c.Err, st.yellow(fmt.Sprintf("↻ %s が利用不可/上限のため %s へフォールバックします", field(prev), m.String())))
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
		return domain.MemberSpec{}, fmt.Errorf("CLI %q は未対応です（codex / claude / agy / pi）", p)
	}
	if hasModel && (m == "" || !models.ValidID(m)) {
		return domain.MemberSpec{}, fmt.Errorf("モデル名 %q が無効です", m)
	}
	if m == models.Default {
		m = ""
	}
	eff := policy.Effort(effortArg)
	if err := eff.Validate(); err != nil {
		return domain.MemberSpec{}, err
	}
	return domain.MemberSpec{Provider: p, Model: m, Effort: eff}, nil
}

func (c Client) handleEffort(d *dialogue, arg string, ctx context.Context, in lineReader) {
	st := c.style()
	if arg == "" {
		choices := []overlayChoice{{label: "default", desc: "CLI の既定値"}}
		for _, e := range policy.Efforts() {
			desc := map[policy.Effort]string{
				policy.EffortLow:    "高速・低消費（Web検索・軽量タスク向け）",
				policy.EffortMedium: "標準バランス",
				policy.EffortHigh:   "深い推論（コーディング向け）",
				policy.EffortXHigh:  "最高難度の設計・レビュー向け",
				policy.EffortMax:    "最大推論（対応 CLI は max、Codex/Agy は xhigh）",
			}[e]
			choices = append(choices, overlayChoice{label: string(e), desc: desc})
		}
		idx, handled := c.chooseOverlay(ctx, c.Out, in, fmt.Sprintf("推論 Effort を選択（現在: %s）", d.effort.Name()), choices)
		if !handled {
			fmt.Fprintf(c.Out, "現在の effort  %s\n/effort default | low | medium | high | xhigh | max\n", field(d.effort.Name()))
			return
		}
		if idx < 0 {
			return
		}
		arg = choices[idx].label
	}
	if arg == "default" {
		d.effort = policy.EffortNone
		fmt.Fprintln(c.Out, st.green("effort を CLI の既定（default）に戻しました"))
		return
	}
	eff := policy.Effort(arg)
	if err := eff.Validate(); err != nil {
		fmt.Fprintln(c.Err, st.red(Safe(err.Error())))
		return
	}
	d.effort = eff
	fmt.Fprintln(c.Out, st.green("effort を "+string(eff)+" に設定しました"))
}

func (c Client) handleOrch(orch *orchestratorState, d *dialogue, arg string) {
	st := c.style()
	switch arg {
	case "":
		orch.enabled = !orch.enabled
	case "on":
		orch.enabled = true
	case "off":
		orch.enabled = false
	default:
		fmt.Fprintln(c.Err, "/orch [on|off]")
		return
	}
	if orch.enabled {
		if !orch.loaded {
			orch.roles = c.settings(false).Team(d.dir)
			orch.loaded = true
		}
		fmt.Fprintln(c.Out, st.green("✦ オーケストレーションモードを有効にしました（タスクに応じて最適モデル＋effort を自動選択し、自律委任を許可します）"))
		return
	}
	fmt.Fprintln(c.Out, st.dim("オーケストレーションモードをオフにしました（現在のモデル "+d.provider+" を固定使用）"))
}

func (c Client) handleTeam(ctx context.Context, orch *orchestratorState, d *dialogue, arg string) {
	if !orch.loaded {
		orch.roles = c.settings(false).Team(d.dir)
		orch.loaded = true
	}
	st := c.style()
	action, rest := split(arg)
	switch action {
	case "", "list":
		if rest != "" {
			fmt.Fprintln(c.Err, "/team [list | set <role> <provider[/model]> [effort] | use <role> | reset]")
			return
		}
		state := "OFF"
		if orch.enabled {
			state = "ON"
		}
		fmt.Fprintf(c.Out, "%s  オーケストレーション %s\n", st.boldCyan("✦ チーム編成"), st.cyan(state))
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
		fmt.Fprintln(c.Out, st.dim("/orch on で自動ルーティング＆自律委任  /team set coding claude/opus xhigh で永続変更  /team use writer で即切替"))
	case "set":
		fields := strings.Fields(rest)
		if len(fields) < 2 || len(fields) > 3 {
			fmt.Fprintln(c.Err, "/team set <role> <provider[/model]> [low|medium|high|xhigh|max]")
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
		if !orch.setRole(fields[0], spec) {
			fmt.Fprintf(c.Err, "ロール %q が見つかりません。/team で一覧を確認できます\n", field(fields[0]))
			return
		}
		saved := ""
		if c.SaveRole != nil {
			if err := c.SaveRole(ctx, fields[0], &spec); err != nil {
				fmt.Fprintln(c.Err, st.yellow("設定ファイルの保存に失敗しました: "+Safe(err.Error())))
			} else {
				saved = " " + st.dim("(保存済)")
			}
		}
		fmt.Fprintf(c.Out, "%s の担当を %s に更新しました%s\n", st.bold(fields[0]), st.provider(spec.String()), saved)
	case "use":
		role, ok := domain.RoleByID(orch.roles, rest)
		if !ok {
			fmt.Fprintf(c.Err, "ロール %q が見つかりません。/team で一覧を確認できます\n", field(rest))
			return
		}
		d.provider = policy.CanonicalProvider(role.Primary.Provider)
		d.model = role.Primary.Model
		d.effort = role.Primary.Effort
		orch.lastRole = role.ID
		fmt.Fprintf(c.Out, "送信先を %s (%s) に切り替えました\n", st.provider(role.Primary.String()), role.ID)
	case "reset":
		if rest != "" {
			fmt.Fprintln(c.Err, "/team reset に引数は不要です")
			return
		}
		orch.roles = domain.DefaultTeam()
		if c.SaveRole != nil {
			if err := c.SaveRole(ctx, "", nil); err != nil {
				fmt.Fprintln(c.Err, st.yellow("設定ファイルのリセットに失敗しました: "+Safe(err.Error())))
			}
		}
		fmt.Fprintln(c.Out, st.green("チーム編成を既定値に戻しました"))
	default:
		fmt.Fprintln(c.Err, "/team [list | set <role> <provider[/model]> [effort] | use <role> | reset]")
	}
}
