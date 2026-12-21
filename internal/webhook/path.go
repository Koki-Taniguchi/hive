package webhook

import (
	"encoding/json"
	"strconv"
	"strings"
)

// ExtractPath walks a decoded JSON value by dot-separated object keys and
// array indexes, such as "commits.0.id". Strings render as is and other
// values as compact JSON. A missing path, an empty segment or JSON null
// reports false.
func ExtractPath(payload any, path string) (string, bool) {
	cur := payload
	for key := range strings.SplitSeq(path, ".") {
		if key == "" {
			return "", false
		}
		switch v := cur.(type) {
		case map[string]any:
			// A missing key reads as nil, the same as JSON null.
			cur = v[key]
		case []any:
			i, err := strconv.Atoi(key)
			if err != nil || i < 0 || i >= len(v) {
				return "", false
			}
			cur = v[i]
		default:
			return "", false
		}
	}
	return text(cur)
}

func text(v any) (string, bool) {
	switch v := v.(type) {
	case nil:
		return "", false
	case string:
		return v, true
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "", false
	}
	return string(b), true
}

// MatchFilters requires every filter to match. No filters match everything.
func MatchFilters(filters []Filter, eventType string, payload any) bool {
	for _, f := range filters {
		if !match(f, eventType, payload) {
			return false
		}
	}
	return true
}

func match(f Filter, eventType string, payload any) bool {
	v, ok := eventType, eventType != ""
	if f.Path != "event" {
		v, ok = ExtractPath(payload, f.Path)
	}
	switch f.Op {
	case OpExists:
		return ok
	case OpEquals:
		return ok && v == f.Value
	case OpNotEquals:
		return !ok || v != f.Value
	case OpContains:
		return ok && strings.Contains(v, f.Value)
	case OpPrefix:
		return ok && strings.HasPrefix(v, f.Value)
	}
	return false
}
