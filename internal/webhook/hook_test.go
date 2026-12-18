package webhook

import (
	"strings"
	"testing"
)

func validHook() Hook {
	return Hook{ID: "h1", Name: "CI", Project: "p", PromptTemplate: "Fix {{event}}", TargetKind: TargetNewThread}
}

func TestHookValidate(t *testing.T) {
	ok := []func(*Hook){
		func(*Hook) {},
		func(h *Hook) { h.TargetKind = TargetReuseThread },
		func(h *Hook) { h.TargetKind = TargetFreshSession },
		func(h *Hook) { h.CoalesceSeconds = MinCoalesceSeconds },
		func(h *Hook) { h.CoalesceSeconds = MaxCoalesceSeconds },
		func(h *Hook) { h.RateLimitPerMin = 1 },
		func(h *Hook) {
			h.Filters = []Filter{{"event", OpExists, ""}, {"a", OpEquals, ""}, {"a", OpNotEquals, "x"}, {"a", OpContains, "x"}, {"a", OpPrefix, "x"}}
		},
	}
	for i, edit := range ok {
		h := validHook()
		edit(&h)
		if err := h.Validate(); err != nil {
			t.Error(i, err)
		}
	}
	bad := map[string]func(*Hook){
		"webhook ID is required":                          func(h *Hook) { h.ID = " " },
		"webhook name is required":                        func(h *Hook) { h.Name = "" },
		"webhook project is required":                     func(h *Hook) { h.Project = "\t" },
		"webhook prompt template is required":             func(h *Hook) { h.PromptTemplate = "" },
		`unknown webhook target ""`:                       func(h *Hook) { h.TargetKind = "" },
		`unknown webhook target "x"`:                      func(h *Hook) { h.TargetKind = "x" },
		"coalesce window must be 0 or 10 to 3600 seconds": func(h *Hook) { h.CoalesceSeconds = MinCoalesceSeconds - 1 },
		"coalesce window must be 0 or 10":                 func(h *Hook) { h.CoalesceSeconds = MaxCoalesceSeconds + 1 },
		"coalesce window must be 0 or":                    func(h *Hook) { h.CoalesceSeconds = -1 },
		"webhook rate limit must be 0 (default 60)":       func(h *Hook) { h.RateLimitPerMin = -1 },
		"filter 2: path is required":                      func(h *Hook) { h.Filters = []Filter{{"a", OpExists, ""}, {" ", OpExists, ""}} },
		`filter 1: unknown operator "regex"`:              func(h *Hook) { h.Filters = []Filter{{"a", "regex", ""}} },
	}
	for want, edit := range bad {
		h := validHook()
		edit(&h)
		if err := h.Validate(); err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
	}
}
