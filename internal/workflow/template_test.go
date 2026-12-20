package workflow

import (
	"math"
	"testing"
)

func TestRenderTemplate(t *testing.T) {
	state := map[string]any{
		"name":   "Ann",
		"count":  3.0,
		"ok":     true,
		"none":   nil,
		"list":   []any{"a", 1.0},
		"user":   map[string]any{"name": "Bo", "team": map[string]any{"id": "t1"}},
		"inject": "{{name}}",
		"nan":    math.NaN(),
		"typed":  map[string]string{"k": "v"},
	}
	cases := map[string]string{
		"":                               "",
		"plain":                          "plain",
		"Hi {{name}}!":                   "Hi Ann!",
		"{{ name }}":                     "Ann",
		"{{user.name}}/{{user.team.id}}": "Bo/t1",
		"{{count}} {{ok}} {{list}}":      `3 true ["a",1]`,
		"{{user.team}}":                  `{"id":"t1"}`,
		"[{{missing}}]":                  "[]",
		"[{{none}}]":                     "[]",
		"[{{name.first}}]":               "[]",
		"[{{user.missing.x}}]":           "[]",
		"[{{}}]":                         "[]",
		"{{inject}}":                     "{{name}}",
		"{{nan}}":                        "NaN",
		"{{typed}}":                      `{"k":"v"}`,
		"[{{typed.k}}]":                  "[]",
		"a {{name":                       "a {{name",
		"{{ {{name}} }}":                 "{{ Ann }}",
		"{{name}}}}":                     "Ann}}",
	}
	for tmpl, want := range cases {
		if got := RenderTemplate(tmpl, state); got != want {
			t.Errorf("RenderTemplate(%q) = %q, want %q", tmpl, got, want)
		}
	}
	if got := RenderTemplate("[{{name}}]", nil); got != "[]" {
		t.Fatal(got)
	}
}
