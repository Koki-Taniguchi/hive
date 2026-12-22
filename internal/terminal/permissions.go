package terminal

import (
	"context"
	"fmt"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// Only a user's explicit choice or the displayed DANGEROUS mode is sent as an
// override. The mode read from the journal is a guard against stale UI, never
// an additional grant. When dangerous is true, by default or by choice, each
// turn of this terminal session sends Bypass.
type permissionChoice struct {
	saved, next policy.Permission
	plan        bool
	auto        bool
	dangerous   bool
}

func hasExplicitPermission(p policy.Permission) bool {
	return p != "" && p != policy.Default && p != policy.Bypass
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
	if p.auto {
		return policy.Auto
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
		return "bypassPermissions (once)"
	}
	return field(mode.Name())
}

func (p *permissionChoice) apply(c *usecase.Submit) {
	if c.Thread != "" {
		c.ExpectedPermission = policy.Permission(p.saved.Name())
	}
	if p.dangerous {
		if c.Provider == "" || policy.Bypass.Validate(c.Provider) == nil {
			c.Permission = policy.Bypass
		}
		return
	}
	if p.auto && p.next == "" {
		if c.Provider == "" || policy.Auto.Validate(c.Provider) == nil {
			c.Permission = policy.Auto
		}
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
			fmt.Fprintln(c.Out, "Currently in plan mode. Select a permission mode to resume normal work.")
		} else if p.dangerous {
			fmt.Fprintf(c.Out, "Next turn  %s  bypassPermissions (session-wide · DANGEROUS)\n", field(provider))
		} else {
			fmt.Fprintf(c.Out, "Next turn  %s  %s\n", field(provider), field(p.current().Name()))
		}
		var names []string
		for _, mode := range policy.Permissions(provider) {
			names = append(names, mode.Name())
		}
		fmt.Fprintf(c.Out, "/permissions <mode>  %s\n", strings.Join(names, " | "))
		fmt.Fprintln(c.Out, "Shortcuts: /auto (auto review) · /dangerous (skip prompts) · /permissions default")
		fmt.Fprintln(c.Out, "bypassPermissions applies to the next turn only and skips command/edit prompts.")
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
		fmt.Fprintln(c.Out, "Exited plan mode. Next turn resumes normal work.")
	}
	if p.dangerous {
		fmt.Fprintln(c.Out, "Disabled DANGEROUS mode.")
	}
	p.plan = false
	p.dangerous = false
	p.auto = chosen == policy.Auto
	p.next = chosen
	if chosen == policy.Bypass {
		fmt.Fprintln(c.Err, "Next turn will skip command/edit prompts. Run /permissions default to cancel.")
	}
}

func permissionDescriptions(provider string) []overlayChoice {
	modes := policy.Permissions(provider)
	choices := make([]overlayChoice, 0, len(modes)+1)
	for _, mode := range modes {
		var desc string
		switch mode {
		case policy.Default:
			desc = "Default (prompt before actions)"
		case policy.WorkspaceWrite:
			desc = "Allow workspace edits & commands (Codex)"
		case policy.AcceptEdits:
			desc = "Auto-approve file edits (Claude Code)"
		case policy.Auto:
			desc = "Provider automatic review (Auto mode)"
		case policy.Bypass:
			desc = "Skip all prompts for next turn only"
		}
		choices = append(choices, overlayChoice{label: mode.Name(), desc: desc})
	}
	choices = append(choices, overlayChoice{
		label: "dangerous",
		desc:  "Skip all prompts for this session (/dangerous)",
	})
	return choices
}

// pickPermission opens a keyboard-selectable permission overlay when raw mode
// is available, falling back to the standard text summary otherwise.
func (c Client) pickPermission(ctx context.Context, provider string, p *permissionChoice, in lineReader) {
	choices := permissionDescriptions(provider)
	idx, handled := c.chooseOverlay(ctx, c.Out, in, fmt.Sprintf("Select permission mode (%s)", field(provider)), choices)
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
	p.auto = true
	p.next = policy.Auto
	fmt.Fprintln(c.Out, st.green("Auto mode enabled ("+field(provider)+"). Use /permissions default to revert."))
}

func (c Client) toggleDangerous(provider string, p *permissionChoice, arg string) {
	st := c.style()
	switch arg {
	case "off":
		p.dangerous = false
		p.auto = false
		p.next = policy.Default
		fmt.Fprintln(c.Out, st.green("DANGEROUS mode disabled (back to default)."))
		return
	case "", "on":
		if arg == "" && p.dangerous {
			p.dangerous = false
			p.auto = false
			p.next = policy.Default
			fmt.Fprintln(c.Out, st.green("DANGEROUS mode disabled (back to default)."))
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
	p.auto = false
	p.dangerous = true
	p.next = policy.Bypass
	fmt.Fprintln(c.Err, st.boldRed("⚠ DANGEROUS mode enabled ("+field(provider)+"): skipping all prompts for this session. Use /dangerous off or /permissions default to disable."))
}
