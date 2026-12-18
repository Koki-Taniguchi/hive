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
		"codex":   {{"gpt-6.3-astra", "GPT-6.3-Astra"}, {"gpt-6.0-luna", "GPT-6.0-Luna"}, {"gpt-6.2-sol", "GPT-6.2-Sol"}, {"gpt-6.2-astra", "GPT-6.2-Astra"}},
		"claude":  {{"opus", "Opus"}, {"fable", "Fable"}, {"sonnet", "Sonnet"}, {"haiku", "Haiku"}},
		"agy":     {{"gemini-4-neon-high", "Gemini 4 Neon (High)"}, {"gemini-4-neon-xhigh", "Gemini 4 Neon (XHigh)"}, {"gemini-4-hydrogen-medium", "Gemini 4 Hydrogen (Medium)"}, {"gemini-4-hydrogen-low", "Gemini 4 Hydrogen (Low)"}, {"gemini-4-carbon-high", "Gemini 4 Carbon (High)"}},
		"pi":      {{"deepseek/deepseek-chat", "DeepSeek (Self-host)"}, {"anthropic/claude-sonnet-4-6", "Claude Sonnet 4.6"}, {"openai/gpt-5.4", "GPT-5.4"}},
		"unknown": nil,
	} {
		want := append([]Option{{"Default", "Provider default"}}, choices...)
		got := Build(provider, Snapshot{}, nil)
		if got.Provider != provider || got.Source != "bundled" || !got.At.IsZero() || !slices.Equal(got.Options, want) {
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
	v := Snapshot{Options: []Option{{"a", "A"}}}
	if v.Valid() {
		t.Fatal("no timestamp")
	}
	v.At = time.Unix(1, 0)
	for _, bad := range [][]Option{nil, {{"a", "A"}, {"a", "B"}}, {{"a", "A"}, {"b", ""}}, {{"Default", "X"}}, {{"-bad", "B"}}} {
		v.Options = bad
		if v.Valid() || !reflect.DeepEqual(Build("pi", v, nil), Build("pi", Snapshot{}, nil)) {
			t.Fatal(bad)
		}
	}
	v.Options = nil
	labels := make(map[string]string)
	for i := 1; i <= 1025; i++ {
		id := fmt.Sprint(i)
		v.Options = append(v.Options, Option{id, id})
		labels[id] = id
		if (i == 1 || i >= 1024) && v.Valid() != (i <= 1024) || (i == 64 || i == 65) && ValidLabels(labels) != (i <= 64) {
			t.Fatal(i)
		}
	}
}

func TestConfiguredNamesPreserveIDsAndDoNotChangeSource(t *testing.T) {
	at := time.Unix(1, 0)
	labels := map[string]string{"z": "Z", "one": "custom", "a": "A"}
	input := []Option{{"two", "Two"}, {"one", "One"}}
	got := Build("claude", Snapshot{at, input}, labels)
	want := []Option{{"Default", "Provider default"}, {"two", "Two"}, {"one", "custom"}, {"a", "A"}, {"z", "Z"}}
	if got.Source != "cache" || got.At != at || got.Provider != "claude" || got.Refresh != "" || !slices.Equal(got.Options, want) {
		t.Fatal(got)
	}
	got.Options[1].Label = "other"
	if !maps.Equal(labels, map[string]string{"z": "Z", "one": "custom", "a": "A"}) || !slices.Equal(input, []Option{{"two", "Two"}, {"one", "One"}}) {
		t.Fatal(input, labels)
	}
}

func TestEveryIDOccursOnceRegardlessOfOverrideOrderProperty(t *testing.T) {
	prop := func(ids, custom []uint8) bool {
		labels, want := map[string]string{}, map[string]string{"Default": "Provider default", "base": "Base"}
		v := Snapshot{At: time.Unix(1, 0), Options: []Option{{"base", "Base"}}}
		for _, n := range ids {
			id := fmt.Sprint(n)
			if _, seen := want[id]; !seen {
				v.Options = append(v.Options, Option{id, "Original"})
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
