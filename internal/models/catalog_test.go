package models

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/testprop"
)

func TestBundledChoices(t *testing.T) {
	for provider, choices := range map[string][]Option{
		"codex":  {{ID: "gpt-6.3-astra", Label: "GPT-6.3-Astra"}, {ID: "gpt-6-luna", Label: "GPT-6-Luna"}, {ID: "gpt-6.2-sol", Label: "GPT-6.2-Sol"}, {ID: "gpt-6.2-astra", Label: "GPT-6.2-Astra"}},
		"claude": {{ID: "claude-opus-5-6", Label: "Opus 5.6"}, {ID: "claude-fable-5-2", Label: "Fable 5.2"}, {ID: "claude-sonnet-5-6", Label: "Sonnet 5.6"}, {ID: "claude-haiku-5-5", Label: "Haiku 5.5"}},
		"agy": {
			{ID: "gemini-4-neon", Label: "Gemini 4 Neon", Efforts: []string{"low", "medium", "high", "xhigh"}},
			{ID: "gemini-4-carbon", Label: "Gemini 4 Carbon", Efforts: []string{"low", "medium", "high"}},
			{ID: "gemini-4-hydrogen", Label: "Gemini 4 Hydrogen", Efforts: []string{"low", "medium", "high", "xhigh"}},
			{ID: "gemini-helium", Label: "Gemini Helium", Efforts: []string{"low", "medium", "high", "xhigh"}},
		},
		"pi":      {{ID: "deepseek/deepseek-chat", Label: "DeepSeek (Self-host)"}, {ID: "anthropic/claude-sonnet-4-6", Label: "Claude Sonnet 4.6"}, {ID: "openai/gpt-5.4", Label: "GPT-5.4"}},
		"unknown": nil,
	} {
		want := append([]Option{{ID: "Default", Label: "Provider default"}}, choices...)
		got := Build(provider, Snapshot{}, nil)
		if got.Provider != provider || got.Source != "bundled" || !got.At.IsZero() || !reflect.DeepEqual(got.Options, want) {
			t.Error(provider, got)
		}
	}
}

func TestModelFieldsAndLimits(t *testing.T) {
	for _, v := range []string{"", " ", " x", "x ", "x\ty", "a\rb", "a\nb", "\x00", "\x1b", "x\u202ey", "x\u2066y", "\xff", strings.Repeat("x", 257)} {
		if ValidID(v) || ValidLabels(map[string]string{v: "Name"}) || ValidLabels(map[string]string{"id": v}) {
			t.Errorf("accepted %q", v)
		}
	}
	if ValidID("-a") || ValidLabels(map[string]string{"-a": "Name"}) || ValidLabels(map[string]string{"Default": "custom"}) {
		t.Fatal("reserved name")
	}
	for _, v := range []string{"a", "x/y.z", "Gemini (High)", "日本語", strings.Repeat("m", 256)} {
		if !ValidID(v) || !ValidLabels(map[string]string{v: v}) {
			t.Errorf("rejected %q", v)
		}
	}
	if !ValidID("Default") || !ValidLabels(map[string]string{"id": "-label"}) {
		t.Fatal("valid override")
	}
}

func TestSnapshotIsAnAtomicNonemptyList(t *testing.T) {
	v := Snapshot{Options: []Option{{ID: "a", Label: "A"}}}
	if v.Valid() {
		t.Fatal("no timestamp")
	}
	v.At = time.Unix(1, 0)
	for _, bad := range [][]Option{nil, {{ID: "a", Label: "A"}, {ID: "a", Label: "B"}}, {{ID: "a", Label: "A"}, {ID: "b", Label: ""}}, {{ID: "Default", Label: "X"}}, {{ID: "-bad", Label: "B"}}} {
		v.Options = bad
		if v.Valid() || !reflect.DeepEqual(Build("pi", v, nil), Build("pi", Snapshot{}, nil)) {
			t.Fatal(bad)
		}
	}
	v.Options = nil
	labels := make(map[string]string)
	for i := 1; i <= 1025; i++ {
		id := fmt.Sprint(i)
		v.Options = append(v.Options, Option{ID: id, Label: id})
		labels[id] = id
		if (i == 1 || i >= 1024) && v.Valid() != (i <= 1024) || (i == 64 || i == 65) && ValidLabels(labels) != (i <= 64) {
			t.Fatal(i)
		}
	}
}

func TestConfiguredNamesPreserveIDsAndDoNotChangeSource(t *testing.T) {
	at := time.Unix(1, 0)
	labels := map[string]string{"z": "Z", "one": "custom", "a": "A"}
	input := []Option{{ID: "two", Label: "Two"}, {ID: "one", Label: "One"}}
	got := Build("claude", Snapshot{at, input}, labels)
	want := []Option{{ID: "Default", Label: "Provider default"}, {ID: "two", Label: "Two"}, {ID: "one", Label: "custom"}, {ID: "a", Label: "A"}, {ID: "z", Label: "Z"}}
	if got.Source != "cache" || got.At != at || got.Provider != "claude" || got.Refresh != "" || !reflect.DeepEqual(got.Options, want) {
		t.Fatal(got)
	}
	got.Options[1].Label = "other"
	if !maps.Equal(labels, map[string]string{"z": "Z", "one": "custom", "a": "A"}) || !reflect.DeepEqual(input, []Option{{ID: "two", Label: "Two"}, {ID: "one", Label: "One"}}) {
		t.Fatal(input, labels)
	}
}

func TestEveryIDOccursOnceRegardlessOfOverrideOrderProperty(t *testing.T) {
	prop := func(ids, custom []uint8) bool {
		labels, want := map[string]string{}, map[string]string{"Default": "Provider default", "base": "Base"}
		v := Snapshot{At: time.Unix(1, 0), Options: []Option{{ID: "base", Label: "Base"}}}
		for _, n := range ids {
			id := fmt.Sprint(n)
			if _, seen := want[id]; !seen {
				v.Options = append(v.Options, Option{ID: id, Label: "Original"})
				want[id] = "Original"
			}
		}
		for _, n := range custom {
			id := fmt.Sprint(n)
			labels[id], want[id] = "Name", "Name"
		}
		for _, o := range Build("pi", v, labels).Options {
			if label, ok := want[o.ID]; !ok || label != o.Label {
				return false
			}
			delete(want, o.ID)
		}
		return len(want) == 0
	}
	testprop.Config{Cases: 160, Seed: 7}.Check(t, prop)
}

func TestProvidersInPickerOrder(t *testing.T) {
	if v := Providers(); !slices.Equal(v, []string{"codex", "claude", "agy", "pi"}) {
		t.Fatal(v)
	}
}

func TestCatalogDoesNotShareEffortsWithTheSnapshot(t *testing.T) {
	s := Snapshot{At: time.Unix(1, 0), Options: []Option{{ID: "a", Label: "A", Efforts: []string{"low"}}}}
	Build("codex", s, nil).Options[1].Efforts[0] = "high"
	if s.Options[0].Efforts[0] != "low" {
		t.Fatal(s)
	}
	shared := []string{"low", "other"}
	s.Options = []Option{{ID: "a", Label: "A", Efforts: shared[:1]}, {ID: "a-high", Label: "A (High)"}}
	if v := Build("agy", s, nil); !slices.Equal(v.Options[1].Efforts, []string{"low", "high"}) || shared[1] != "other" {
		t.Fatal(v, shared)
	}
}
