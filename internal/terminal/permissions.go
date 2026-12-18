package terminal

import (
	"fmt"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// Only a user's explicit choice is sent as an override. The mode read from
// the journal is a guard against stale UI, never an additional grant.
type permissionChoice struct {
	saved, next policy.Permission
	plan        bool
}

func (c Client) supportsPlan(name string) bool {
	return c.Capabilities != nil && c.Capabilities(name).Plan
}

func (p permissionChoice) current() policy.Permission {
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
	c.Permission = p.next
	if p.next == policy.Bypass {
		p.next = policy.Default
	}
}

func (c Client) permissions(provider string, p *permissionChoice, arg string) {
	if arg == "" {
		if p.plan {
			fmt.Fprintln(c.Out, "計画モードです。権限を選ぶと通常の作業に戻ります。")
		} else {
			fmt.Fprintf(c.Out, "次の送信  %s  %s\n", field(provider), field(p.current().Name()))
		}
		var names []string
		for _, mode := range policy.Permissions(provider) {
			names = append(names, mode.Name())
		}
		fmt.Fprintf(c.Out, "/permissions モード  %s\n", strings.Join(names, " | "))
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
	p.plan = false
	p.next = chosen
	if chosen == policy.Bypass {
		fmt.Fprintln(c.Err, "次の依頼では確認なしでコマンド実行やファイル変更が可能です。/permissions default で解除できます。")
	}
}
