package policy

import (
	"fmt"
	"slices"
)

// Permission is a provider-enforced mode. A missing request inherits an
// eligible thread choice. Explicit "default" clears that choice.
type Permission string

const (
	Default        Permission = "default"
	AcceptEdits    Permission = "acceptEdits"
	WorkspaceWrite Permission = "workspace-write"
	Auto           Permission = "auto"
	Bypass         Permission = "bypassPermissions"
)

// Keep the distinction between approving selected edits and permitting
// sandboxed commands that can write to the workspace.
func Permissions(provider string) []Permission {
	switch CanonicalProvider(provider) {
	case "codex":
		return []Permission{Default, WorkspaceWrite, Auto, Bypass}
	case "claude":
		return []Permission{Default, AcceptEdits, Auto, Bypass}
	case "agy":
		return []Permission{Default, Auto, Bypass}
	case "pi":
		return []Permission{Default, Bypass}
	}
	return []Permission{Default}
}

func (p Permission) Name() string {
	if p == "" {
		return string(Default)
	}
	return string(p)
}

func (p Permission) Validate(provider string) error {
	if p != "" && !slices.Contains(Permissions(provider), p) {
		return fmt.Errorf("permission mode %q is not supported by %s (valid: %v)", p, provider, Permissions(provider))
	}
	return nil
}

// Keep a default effective mode zero-valued for old journal entries and
// equality checks. A queued command cannot inherit authority from another
// request that may not even have existed at enqueue time.
func SelectPermission(from, to Target, saved, requested Permission, queued bool) (Permission, error) {
	if requested != "" {
		if err := requested.Validate(to.Provider); err != nil {
			return "", err
		}
		if requested == Default {
			return "", nil
		}
		return requested, nil
	}
	if saved == Default || saved == Bypass || queued || from.Provider != to.Provider || from.Profile != to.Profile || saved.Validate(to.Provider) != nil {
		return "", nil
	}
	return saved, nil
}
