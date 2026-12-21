package policy

import (
	"fmt"
	"slices"
)

// Effort selects the reasoning budget passed to providers that support it.
// An empty Effort leaves the CLI's default unchanged.
type Effort string

const (
	EffortNone       Effort = ""
	EffortLow        Effort = "low"
	EffortMedium     Effort = "medium"
	EffortHigh       Effort = "high"
	EffortXHigh      Effort = "xhigh"
	EffortMax        Effort = "max"
	EffortUltra      Effort = "ultra"
	EffortPersistent Effort = "persistent"
)

// Efforts returns the common levels when a model has no capability data.
func Efforts() []Effort {
	return []Effort{EffortLow, EffortMedium, EffortHigh, EffortXHigh, EffortMax}
}

// Validate checks that e is empty or a recognized effort level.
func (e Effort) Validate() error {
	if e != "" && e != EffortUltra && e != EffortPersistent && !slices.Contains(Efforts(), e) {
		return fmt.Errorf("invalid effort %q", e)
	}
	return nil
}

func (e Effort) ValidateFor(provider string) error {
	if (e == EffortUltra || e == EffortPersistent) && CanonicalProvider(provider) != "codex" {
		return fmt.Errorf("invalid effort %q for %s", e, provider)
	}
	return e.Validate()
}

// Name returns a human-readable label for e.
func (e Effort) Name() string {
	if e == "" {
		return "default"
	}
	return string(e)
}
