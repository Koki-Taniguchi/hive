package webhook

import (
	"encoding/json"
	"testing"
)

func decode(t *testing.T, raw string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

const samplePayload = `{
	"action": "opened",
	"number": 42,
	"draft": false,
	"merged_at": null,
	"pull_request": {"title": "Fix <bug> & $HOME", "labels": [{"name": "ci"}]},
	"repository": {"full_name": "o/r"},
	"commits": [{"id": "abc"}, {"id": "def"}],
	"": "blank key"
}`

func TestExtractPath(t *testing.T) {
	p := decode(t, samplePayload)
	found := map[string]string{
		"action":                     "opened",
		"number":                     "42",
		"draft":                      "false",
		"pull_request.title":         "Fix <bug> & $HOME",
		"pull_request.labels.0.name": "ci",
		"repository.full_name":       "o/r",
		"repository":                 `{"full_name":"o/r"}`,
		"commits.0.id":               "abc",
		"commits.1.id":               "def",
		"commits.1":                  `{"id":"def"}`,
	}
	for path, want := range found {
		if got, ok := ExtractPath(p, path); !ok || got != want {
			t.Errorf("%s: %q %v", path, got, ok)
		}
	}
	for _, path := range []string{"", ".action", "action.", "missing", "merged_at", "commits.2.id", "commits.-1.id", "commits.x", "action.x", "pull_request..title", "number.0"} {
		if got, ok := ExtractPath(p, path); ok || got != "" {
			t.Errorf("%s: %q %v", path, got, ok)
		}
	}
	if got, ok := ExtractPath(map[string]any{"f": func() {}}, "f"); ok || got != "" {
		t.Error("unencodable value", got, ok)
	}
	if got, ok := ExtractPath(nil, "a"); ok || got != "" {
		t.Error("nil payload", got, ok)
	}
}

func TestMatchFilters(t *testing.T) {
	p := decode(t, samplePayload)
	cases := []struct {
		filters []Filter
		want    bool
	}{
		{nil, true},
		{[]Filter{{"event", OpEquals, "pull_request"}}, true},
		{[]Filter{{"event", OpEquals, "push"}}, false},
		{[]Filter{{"event", OpExists, ""}}, true},
		{[]Filter{{"action", OpExists, ""}}, true},
		{[]Filter{{"merged_at", OpExists, ""}}, false},
		{[]Filter{{"missing", OpExists, ""}}, false},
		{[]Filter{{"action", OpEquals, "opened"}}, true},
		{[]Filter{{"action", OpEquals, "closed"}}, false},
		{[]Filter{{"missing", OpEquals, ""}}, false},
		{[]Filter{{"action", OpNotEquals, "closed"}}, true},
		{[]Filter{{"action", OpNotEquals, "opened"}}, false},
		{[]Filter{{"missing", OpNotEquals, "opened"}}, true},
		{[]Filter{{"missing", OpNotEquals, ""}}, true},
		{[]Filter{{"pull_request.title", OpContains, "<bug>"}}, true},
		{[]Filter{{"pull_request.title", OpContains, "feature"}}, false},
		{[]Filter{{"missing", OpContains, ""}}, false},
		{[]Filter{{"repository.full_name", OpPrefix, "o/"}}, true},
		{[]Filter{{"repository.full_name", OpPrefix, "r/"}}, false},
		{[]Filter{{"missing", OpPrefix, ""}}, false},
		{[]Filter{{"action", "regex", "opened"}}, false},
		{[]Filter{{"action", OpEquals, "opened"}, {"number", OpEquals, "42"}}, true},
		{[]Filter{{"action", OpEquals, "opened"}, {"number", OpEquals, "43"}}, false},
	}
	for _, c := range cases {
		if got := MatchFilters(c.filters, "pull_request", p); got != c.want {
			t.Errorf("%v: %v", c.filters, got)
		}
	}
	// A payload field named "event" never shadows the event type.
	shadow := map[string]any{"event": "push"}
	if MatchFilters([]Filter{{"event", OpEquals, "push"}}, "pull_request", shadow) {
		t.Error("payload shadowed the event type")
	}
	if MatchFilters([]Filter{{"event", OpExists, ""}}, "", shadow) {
		t.Error("an empty event type exists")
	}
}
