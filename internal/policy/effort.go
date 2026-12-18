package policy

import (
	"fmt"
	"slices"
)

// Effort selects the reasoning budget passed to providers that support it.
// An empty Effort leaves the CLI's default unchanged.
type Effort string

const (
	EffortNone   Effort = ""
	EffortLow    Effort = "low"
	EffortMedium Effort = "medium"
	EffortHigh   Effort = "high"
	EffortXHigh  Effort = "xhigh"
	EffortMax    Effort = "max"
)

// Efforts returns all supported effort levels in ascending order.
func Efforts() []Effort {
	return []Effort{EffortLow, EffortMedium, EffortHigh, EffortXHigh, EffortMax}
}

// Validate checks that e is empty or a recognized effort level.
func (e Effort) Validate() error {
	if e != "" && !slices.Contains(Efforts(), e) {
		return fmt.Errorf("invalid effort %q (valid: %v)", e, Efforts())
	}
	return nil
}

// Name returns a human-readable label for e.
func (e Effort) Name() string {
	if e == "" {
		return "default"
	}
	return string(e)
}
