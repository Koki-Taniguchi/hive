package models

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"
)

func TestAgyCatalogCoalescesVariantsAndPreservesLabels(t *testing.T) {
	raw := Snapshot{At: time.Unix(1, 0), Options: []Option{
		{ID: "gemini-4-carbon-medium", Label: "Gemini Carbon (Medium)"},
		{ID: "gemini-helium-xhigh", Label: "Helium (XHigh)"},
		{ID: "gemini-4-carbon-low", Label: "Gemini Carbon (Low)"},
		{ID: "gemini-4-carbon-high", Label: "Gemini Carbon (High)"},
		{ID: "gemini-pro-orchestrator", Label: "Orchestrator (Carbon)"},
		{ID: "else-next-low", Label: "Another Model (Low)"},
		{ID: "else-next", Label: "Another Model"},
	}}
	labels := map[string]string{"gemini-4-carbon-high": "old", "gemini-4-carbon": "My Carbon", "gemini-helium-xhigh": "My Helium", "extra": "Local"}
	v := Build("agy", raw, labels)
	want := []Option{
		{ID: Default, Label: "Provider default"},
		{ID: "gemini-4-carbon", Label: "My Carbon", Efforts: []string{"low", "medium", "high"}},
		{ID: "gemini-helium", Label: "My Helium", Efforts: []string{"xhigh"}},
		{ID: "gemini-pro-orchestrator", Label: "Orchestrator (Carbon)", Efforts: []string{}},
		{ID: "else-next", Label: "Another Model", Efforts: []string{"low"}},
		{ID: "extra", Label: "Local"},
	}
	if v.Source != "cache" || !reflect.DeepEqual(v.Options, want) || len(labels) != 4 || labels["gemini-helium-xhigh"] != "My Helium" {
		t.Fatal(v, labels)
	}
	v = Build("agy", raw, nil)
	if v.Options[1].Label != "Gemini Carbon" || v.Options[2].Label != "Helium" || raw.Options[0].ID != "gemini-4-carbon-medium" || raw.Options[0].Efforts != nil {
		t.Fatal(v, raw)
	}
	other := Build("pi", raw, nil)
	if !reflect.DeepEqual(other.Options[1:], raw.Options) {
		t.Fatal(other)
	}
	for _, id := range []string{"gemini-pro-orchestrator", "custom-low-latency", "custom-ultrahigh", "-max", "Default-high"} {
		if base, e := AgyVariant(id); base != id || e != "" {
			t.Fatal(id, base, e)
		}
	}
}

func TestEffortMetadataSurvivesCacheRoundTrip(t *testing.T) {
	for _, levels := range [][]string{nil, {}, {"low", "high", "future_tier"}} {
		o := Option{ID: "v", Label: "V", Efforts: levels}
		b, err := json.Marshal(o)
		var read Option
		if err != nil || json.Unmarshal(b, &read) != nil || !read.Valid() || !reflect.DeepEqual(read, o) {
			t.Fatal(string(b), read)
		}
	}
	for _, levels := range [][]string{{""}, {"high", "high"}, {"--bad\n"}, {"non ascii"}, {"\x1b[0m"}, slices.Repeat([]string{"tier"}, 33)} {
		if (Option{ID: "v", Label: "V", Efforts: levels}).Valid() {
			t.Fatal(levels)
		}
	}
}
