package managed

import (
	"fmt"
	"maps"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

var providers = []string{"codex", "claude", "agy", "pi"}

// A lock without a default keeps hive's built-in value.
func (p Policy) provider() string {
	if name := canonical(p.Defaults.Provider); name != "" {
		return name
	}
	return "codex"
}

// The default model belongs to the default CLI. Any other CLI uses its own.
func (p Policy) model(provider string) string {
	if provider != p.provider() || p.Defaults.Model == "Default" {
		return ""
	}
	model, _ := domain.ModelEffort(provider, p.Defaults.Model, "")
	return model
}

// Ceiling is the strongest permission mode a turn may use, or empty when there
// is no limit. A locked mode is a ceiling as well: plan mode, read-only roles
// and delegated tasks still run with less.
func (p Policy) Ceiling() policy.Permission {
	if !p.IsLocked("permission_mode") {
		return p.MaxPermission
	}
	locked := p.Defaults.Permission
	if locked == "" {
		locked = policy.Default
	}
	if p.MaxPermission != "" && permissionRank(p.MaxPermission) <= permissionRank(locked) {
		return p.MaxPermission
	}
	return locked
}

// CheckRun decides whether a turn may start. It refuses instead of silently
// running something other than what was asked for.
func (p Policy) CheckRun(target policy.Target, mode policy.Permission) error {
	if err := p.CheckProvider(target.Provider); err != nil {
		return err
	}
	name := canonical(target.Provider)
	if want := p.model(name); p.IsLocked("model") {
		if model, _ := domain.ModelEffort(name, target.Model, ""); model != want {
			if want == "" {
				return fmt.Errorf("%w: model is locked to the default of %s", ErrPolicyViolation, name)
			}
			return fmt.Errorf("%w: model is locked to %q", ErrPolicyViolation, want)
		}
	}
	if mode == "" {
		mode = policy.Default
	}
	if !p.within(mode) {
		return fmt.Errorf("%w: permission mode %q exceeds %q", ErrPolicyViolation, mode, p.Ceiling())
	}
	return nil
}

func (p Policy) within(mode policy.Permission) bool {
	_, err := Policy{MaxPermission: p.Ceiling()}.EnforcePermission(mode)
	return err == nil
}

// Apply shows the policy to everything that reads settings, so defaults take
// effect and automatic choices avoid what CheckRun would refuse.
func (p Policy) Apply(s domain.Settings) domain.Settings {
	projects := make(map[string]domain.Preferences, len(s.Projects))
	for path, v := range s.Projects {
		projects[path] = p.restrict(v, s.Team(path), false)
	}
	return domain.Settings{Defaults: p.restrict(s.Defaults, s.Team(""), true), Projects: projects}
}

func (p Policy) restrict(v domain.Preferences, team []domain.RoleSpec, defaults bool) domain.Preferences {
	fill := func(field string, value *string, managed string) {
		switch {
		case p.IsLocked(field) && !defaults:
			*value = "" // the defaults hold the locked value
		case p.IsLocked(field) || defaults && *value == "":
			*value = managed
		}
	}
	if p.IsLocked("provider") || p.Defaults.Provider != "" {
		fill("provider", &v.Provider, p.provider())
	}
	v.Providers = maps.Clone(v.Providers)
	if v.Providers == nil {
		v.Providers = make(map[string]domain.ProviderPreferences)
	}
	for _, name := range providers {
		own := v.Providers[name]
		if p.CheckProvider(name) != nil {
			own.Enabled = new(false)
		}
		fill("model", &own.Model, p.model(name))
		mode := p.Defaults.Permission
		if mode == policy.Bypass || mode.Validate(name) != nil {
			mode = "" // settings never hold a bypass
		}
		permission := string(own.Permission)
		fill("permission_mode", &permission, string(mode))
		own.Permission = policy.Permission(permission)
		if own.Permission != "" && !p.within(own.Permission) {
			own.Permission = policy.Default
		}
		v.Providers[name] = own
	}
	if p.IsLocked("model") {
		v.Team.Roles = make(map[string]domain.RoleSpec, len(team))
		for _, role := range team {
			v.Team.Roles[role.ID] = p.pin(role)
		}
	}
	return v
}

// pin gives every member of a role the locked model.
func (p Policy) pin(role domain.RoleSpec) domain.RoleSpec {
	var members []domain.MemberSpec
	seen := make(map[string]bool)
	for _, m := range append([]domain.MemberSpec{role.Primary}, role.Fallback...) {
		m.Model = p.model(policy.CanonicalProvider(m.Provider))
		if !seen[m.Target()] {
			seen[m.Target()] = true
			members = append(members, m)
		}
	}
	// An empty fallback would bring back the bundled one, with its own models.
	role.Primary, role.Fallback = members[0], members[min(1, len(members)-1):]
	return role
}
