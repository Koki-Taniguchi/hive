// Package managed implements administrator-enforced managed policies (OPS-14, J-07).
// It parses and validates policy JSON strictly (fail-closed) and enforces ceilings
// on permission modes, providers, relays, webhooks, worktree commands, telemetry,
// and updates without performing any I/O.
package managed

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

var (
	ErrInvalidPolicy   = errors.New("invalid managed policy")
	ErrPolicyViolation = errors.New("blocked by managed policy")
)

var validLockedFields = []string{
	"provider",
	"model",
	"permission_mode",
	"webhooks",
	"relay",
	"worktree_commands",
	"telemetry",
	"updates",
}

// Defaults sets administrator-provided baseline preferences.
type Defaults struct {
	Provider   string            `json:"provider,omitempty"`
	Model      string            `json:"model,omitempty"`
	Permission policy.Permission `json:"permission_mode,omitempty"`
}

// Policy defines enterprise/administrator defaults, locks, and ceilings (OPS-14).
type Policy struct {
	Version               int               `json:"version"`
	Defaults              Defaults          `json:"defaults,omitzero"`
	Locked                []string          `json:"locked,omitempty"`
	MaxPermission         policy.Permission `json:"max_permission,omitempty"`
	AllowRelay            *bool             `json:"allow_relay,omitempty"`
	AllowWebhooks         *bool             `json:"allow_webhooks,omitempty"`
	AllowWorktreeCommands *bool             `json:"allow_worktree_commands,omitempty"`
	AllowTelemetry        *bool             `json:"allow_telemetry,omitempty"`
	AllowUpdates          *bool             `json:"allow_updates,omitempty"`
	AllowedProviders      []string          `json:"allowed_providers,omitempty"`
	DeniedProviders       []string          `json:"denied_providers,omitempty"`
}

// Parse strictly decodes a managed policy JSON document. Unknown fields,
// trailing data, or invalid constraints return ErrInvalidPolicy (fail-closed).
func Parse(raw []byte) (Policy, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return Policy{}, fmt.Errorf("%w: empty document", ErrInvalidPolicy)
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	var p Policy
	if err := dec.Decode(&p); err != nil {
		return Policy{}, fmt.Errorf("%w: %v", ErrInvalidPolicy, err)
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return Policy{}, fmt.Errorf("%w: trailing data after policy object", ErrInvalidPolicy)
	}
	if err := p.Validate(); err != nil {
		return Policy{}, err
	}
	return p, nil
}

// Validate checks policy schema version, permission levels, locks, and consistency.
func (p Policy) Validate() error {
	if p.Version != 1 {
		return fmt.Errorf("%w: unsupported version %d (expected 1)", ErrInvalidPolicy, p.Version)
	}
	if p.MaxPermission != "" && !validPermission(p.MaxPermission) {
		return fmt.Errorf("%w: unknown max_permission %q", ErrInvalidPolicy, p.MaxPermission)
	}
	if p.Defaults.Permission != "" && !validPermission(p.Defaults.Permission) {
		return fmt.Errorf("%w: unknown defaults.permission_mode %q", ErrInvalidPolicy, p.Defaults.Permission)
	}
	for _, field := range p.Locked {
		if !slices.Contains(validLockedFields, field) {
			return fmt.Errorf("%w: unknown locked field %q", ErrInvalidPolicy, field)
		}
	}
	for _, name := range p.AllowedProviders {
		if strings.TrimSpace(name) == "" {
			return fmt.Errorf("%w: allowed_providers contains empty entry", ErrInvalidPolicy)
		}
	}
	for _, name := range p.DeniedProviders {
		if strings.TrimSpace(name) == "" {
			return fmt.Errorf("%w: denied_providers contains empty entry", ErrInvalidPolicy)
		}
	}
	if p.Defaults.Permission != "" {
		if _, err := p.EnforcePermission(p.Defaults.Permission); err != nil {
			return fmt.Errorf("%w: defaults.permission_mode exceeds max_permission", ErrInvalidPolicy)
		}
	}
	if p.Defaults.Provider != "" {
		if !slices.Contains(providers, canonical(p.Defaults.Provider)) {
			return fmt.Errorf("%w: unknown defaults.provider %q", ErrInvalidPolicy, p.Defaults.Provider)
		}
		if err := p.CheckProvider(p.Defaults.Provider); err != nil {
			return fmt.Errorf("%w: defaults.provider is disallowed", ErrInvalidPolicy)
		}
	}
	if err := domain.ValidateModel(p.Defaults.Model); err != nil {
		return fmt.Errorf("%w: defaults.model: %v", ErrInvalidPolicy, err)
	}
	return nil
}

func validPermission(perm policy.Permission) bool {
	switch perm {
	case policy.Default, policy.AcceptEdits, policy.WorkspaceWrite, policy.Auto, policy.Bypass:
		return true
	default:
		return false
	}
}

func permissionRank(perm policy.Permission) int {
	switch perm {
	case "", policy.Default:
		return 0
	case policy.AcceptEdits, policy.WorkspaceWrite:
		return 1
	case policy.Auto:
		return 2
	case policy.Bypass:
		return 3
	default:
		return 99
	}
}

// EnforcePermission verifies requested does not exceed MaxPermission.
func (p Policy) EnforcePermission(requested policy.Permission) (policy.Permission, error) {
	if requested == "" {
		if p.Defaults.Permission != "" {
			return p.Defaults.Permission, nil
		}
		return policy.Default, nil
	}
	if !validPermission(requested) {
		return "", fmt.Errorf("%w: unknown permission mode %q", ErrPolicyViolation, requested)
	}
	if p.MaxPermission != "" && permissionRank(requested) > permissionRank(p.MaxPermission) {
		return "", fmt.Errorf("%w: permission mode %q exceeds max_permission %q", ErrPolicyViolation, requested, p.MaxPermission)
	}
	return requested, nil
}

func canonical(name string) string {
	return policy.CanonicalProvider(strings.ToLower(strings.TrimSpace(name)))
}

// CheckProvider verifies provider is permitted by AllowedProviders,
// DeniedProviders and a locked provider.
func (p Policy) CheckProvider(provider string) error {
	norm := canonical(provider)
	if norm == "" {
		return nil
	}
	for _, d := range p.DeniedProviders {
		if canonical(d) == norm {
			return fmt.Errorf("%w: provider %q is denied", ErrPolicyViolation, provider)
		}
	}
	if p.IsLocked("provider") && norm != p.provider() {
		return fmt.Errorf("%w: provider is locked to %q", ErrPolicyViolation, p.provider())
	}
	if len(p.AllowedProviders) > 0 {
		for _, a := range p.AllowedProviders {
			if canonical(a) == norm {
				return nil
			}
		}
		return fmt.Errorf("%w: provider %q is not in allowed_providers", ErrPolicyViolation, provider)
	}
	return nil
}

func boolOrTrue(v *bool) bool {
	if v == nil {
		return true
	}
	return *v
}

func (p Policy) RelayAllowed() bool            { return boolOrTrue(p.AllowRelay) }
func (p Policy) WebhooksAllowed() bool         { return boolOrTrue(p.AllowWebhooks) }
func (p Policy) WorktreeCommandsAllowed() bool { return boolOrTrue(p.AllowWorktreeCommands) }
func (p Policy) TelemetryAllowed() bool        { return boolOrTrue(p.AllowTelemetry) }
func (p Policy) UpdatesAllowed() bool          { return boolOrTrue(p.AllowUpdates) }

func (p Policy) IsLocked(field string) bool {
	return slices.Contains(p.Locked, field)
}

// EffectiveSettings merges administrator defaults with user overrides while
// preventing overrides of any field listed in Locked.
func (p Policy) EffectiveSettings(user map[string]string) map[string]string {
	out := map[string]string{}
	if p.Defaults.Provider != "" {
		out["provider"] = p.Defaults.Provider
	}
	if p.Defaults.Model != "" {
		out["model"] = p.Defaults.Model
	}
	if p.Defaults.Permission != "" {
		out["permission_mode"] = string(p.Defaults.Permission)
	}
	for _, k := range slices.Sorted(maps.Keys(user)) {
		if p.IsLocked(k) {
			continue
		}
		out[k] = user[k]
	}
	return out
}

// RenderTemplate returns a starter managed policy JSON document for `hive policy templates`.
func RenderTemplate(profile string) (string, error) {
	t, f := true, false
	var p Policy
	switch strings.ToLower(strings.TrimSpace(profile)) {
	case "", "standard":
		p = Policy{
			Version:               1,
			Defaults:              Defaults{Permission: policy.Auto},
			MaxPermission:         policy.Auto,
			AllowRelay:            &f,
			AllowWebhooks:         &t,
			AllowWorktreeCommands: &t,
			AllowTelemetry:        &f,
			AllowUpdates:          &t,
		}
	case "strict":
		p = Policy{
			Version:               1,
			Defaults:              Defaults{Provider: "claude", Permission: policy.Default},
			Locked:                []string{"permission_mode", "webhooks", "relay", "worktree_commands", "telemetry"},
			MaxPermission:         policy.AcceptEdits,
			AllowRelay:            &f,
			AllowWebhooks:         &f,
			AllowWorktreeCommands: &f,
			AllowTelemetry:        &f,
			AllowUpdates:          &f,
			AllowedProviders:      []string{"claude", "codex"},
		}
	case "enterprise":
		p = Policy{
			Version:               1,
			Defaults:              Defaults{Provider: "codex", Permission: policy.Auto},
			Locked:                []string{"telemetry", "relay"},
			MaxPermission:         policy.Auto,
			AllowRelay:            &f,
			AllowWebhooks:         &t,
			AllowWorktreeCommands: &f,
			AllowTelemetry:        &f,
			AllowUpdates:          &t,
			AllowedProviders:      []string{"claude", "codex", "agy"},
		}
	default:
		return "", fmt.Errorf("unknown policy template %q (valid: standard, strict, enterprise)", profile)
	}
	raw, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return "", err
	}
	return string(raw) + "\n", nil
}
