package terminal

import (
	"context"
	"fmt"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// Only a user's explicit choice is sent as an override. The mode read from
// the journal is a guard against stale UI, never an additional grant.
// When dangerous is true, the user explicitly opted into session-wide
// bypassPermissions in this terminal session so each turn sends Bypass.
type permissionChoice struct {
	saved, next policy.Permission
	plan        bool
	dangerous   bool
}

func (c Client) supportsPlan(name string) bool {
	return c.Capabilities != nil && c.Capabilities(name).Plan
}

func (p permissionChoice) current() policy.Permission {
	if p.dangerous {
		return policy.Bypass
	}
	if p.next != "" {
		return p.next
	}
	if p.saved == policy.Bypass {
		return policy.Default
	}
	return p.saved
}

func (p permissionChoice) display() string {
	if p.plan {
		return "plan"
	}
	if p.dangerous {
		return "DANGEROUS"
	}
	mode := p.current()
	if mode == "" || mode == policy.Default {
		return ""
	}
	if mode == policy.Bypass {
		return "bypassPermissions（今回のみ）"
	}
	return field(mode.Name())
}

func (p *permissionChoice) apply(c *usecase.Submit) {
	if c.Thread != "" {
		c.ExpectedPermission = policy.Permission(p.saved.Name())
	}
	if p.dangerous {
		c.Permission = policy.Bypass
		return
	}
	c.Permission = p.next
	if p.next == policy.Bypass {
		p.next = policy.Default
	}
}

func (c Client) permissions(provider string, p *permissionChoice, arg string) {
	if arg == "" {
		if p.plan {
			fmt.Fprintln(c.Out, "計画モードです。権限を選ぶと通常の作業に戻ります。")
		} else if p.dangerous {
			fmt.Fprintf(c.Out, "次の送信  %s  bypassPermissions（セッション継続・DANGEROUS）\n", field(provider))
		} else {
			fmt.Fprintf(c.Out, "次の送信  %s  %s\n", field(provider), field(p.current().Name()))
		}
		var names []string
		for _, mode := range policy.Permissions(provider) {
			names = append(names, mode.Name())
		}
		fmt.Fprintf(c.Out, "/permissions モード  %s\n", strings.Join(names, " | "))
		fmt.Fprintln(c.Out, "ショートカット  /auto（自動審査モード）  /dangerous（確認なし継続）  /permissions default（通常に戻す）")
		fmt.Fprintln(c.Out, "bypassPermissions は今回のみ。確認なしでコマンドやファイル変更を許可します。")
		return
	}
	chosen := policy.Permission(arg)
	if err := chosen.Validate(provider); err != nil {
		if p.next == policy.Bypass {
			p.next = policy.Default
		}
		fmt.Fprintln(c.Err, Safe(err.Error()))
		return
	}
	if p.plan {
		fmt.Fprintln(c.Out, "計画モードを解除しました。次の送信から通常の作業に戻ります。")
	}
	if p.dangerous {
		fmt.Fprintln(c.Out, "DANGEROUS モードを解除しました。")
	}
	p.plan = false
	p.dangerous = false
	p.next = chosen
	if chosen == policy.Bypass {
		fmt.Fprintln(c.Err, "次の依頼では確認なしでコマンド実行やファイル変更が可能です。/permissions default で解除できます。")
	}
}

func permissionDescriptions(provider string) []overlayChoice {
	modes := policy.Permissions(provider)
	choices := make([]overlayChoice, 0, len(modes)+1)
	for _, mode := range modes {
		var desc string
		switch mode {
		case policy.Default:
			desc = "初期設定（操作ごとに確認）"
		case policy.WorkspaceWrite:
			desc = "作業先内の編集・コマンドを許可（Codex）"
		case policy.AcceptEdits:
			desc = "ファイル編集を自動承認（Claude Code）"
		case policy.Auto:
			desc = "プロバイダの自動審査に任せる（Auto mode）"
		case policy.Bypass:
			desc = "今回のみ確認なしで全許可"
		}
		choices = append(choices, overlayChoice{label: mode.Name(), desc: desc})
	}
	choices = append(choices, overlayChoice{
		label: "dangerous",
		desc:  "セッション中ずっと確認なしで全許可（/dangerous）",
	})
	return choices
}

// pickPermission opens a keyboard-selectable permission overlay when raw mode
// is available, falling back to the standard text summary otherwise.
func (c Client) pickPermission(ctx context.Context, provider string, p *permissionChoice, in lineReader) {
	choices := permissionDescriptions(provider)
	idx, handled := c.chooseOverlay(ctx, c.Out, in, fmt.Sprintf("権限モードを選択 (%s)", field(provider)), choices)
	if !handled {
		c.permissions(provider, p, "")
		return
	}
	if idx < 0 {
		return
	}
	if idx == len(choices)-1 {
		c.toggleDangerous(provider, p, "on")
		return
	}
	c.permissions(provider, p, choices[idx].label)
}

func (c Client) enableAuto(provider string, p *permissionChoice, arg string) {
	st := c.style()
	if arg == "off" {
		c.permissions(provider, p, string(policy.Default))
		return
	}
	if arg != "" && arg != "on" {
		fmt.Fprintln(c.Err, "/auto [on|off]")
		return
	}
	if err := policy.Auto.Validate(provider); err != nil {
		fmt.Fprintln(c.Err, st.yellow(Safe(err.Error())))
		return
	}
	p.plan = false
	p.dangerous = false
	p.next = policy.Auto
	fmt.Fprintln(c.Out, st.green("Auto モードを有効にしました（"+field(provider)+"）。/permissions default で通常に戻ります。"))
}

func (c Client) toggleDangerous(provider string, p *permissionChoice, arg string) {
	st := c.style()
	switch arg {
	case "off":
		p.dangerous = false
		p.next = policy.Default
		fmt.Fprintln(c.Out, st.green("DANGEROUS モードを解除し、default に戻しました。"))
		return
	case "", "on":
		if arg == "" && p.dangerous {
			p.dangerous = false
			p.next = policy.Default
			fmt.Fprintln(c.Out, st.green("DANGEROUS モードを解除し、default に戻しました。"))
			return
		}
	default:
		fmt.Fprintln(c.Err, "/dangerous [on|off]")
		return
	}
	if err := policy.Bypass.Validate(provider); err != nil {
		fmt.Fprintln(c.Err, st.red(Safe(err.Error())))
		return
	}
	p.plan = false
	p.dangerous = true
	p.next = policy.Bypass
	fmt.Fprintln(c.Err, st.boldRed("⚠ DANGEROUS モードを有効にしました（"+field(provider)+"）: このセッションのすべての依頼を確認なしで実行します。/dangerous off または /permissions default で解除できます。"))
}
