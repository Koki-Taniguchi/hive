package workflow

import (
	"encoding/json"
	"fmt"
	"strings"
)

// RenderTemplate replaces each {{key}} or {{nested.key}} with the value from
// state, walking nested map[string]any values. Strings render as is and other
// values as compact JSON. A missing key renders as an empty string. A "{{"
// without a closing "}}" before the next "{{" stays literal. Inserted values
// are never scanned for placeholders again.
func RenderTemplate(tmpl string, state map[string]any) string {
	parts := strings.Split(tmpl, "{{")
	var b strings.Builder
	b.WriteString(parts[0])
	for _, part := range parts[1:] {
		name, after, ok := strings.Cut(part, "}}")
		if !ok {
			b.WriteString("{{" + part)
			continue
		}
		b.WriteString(lookup(state, strings.TrimSpace(name)))
		b.WriteString(after)
	}
	return b.String()
}

func lookup(state map[string]any, name string) string {
	var cur any = state
	for _, key := range strings.Split(name, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return ""
		}
		cur = m[key]
	}
	switch v := cur.(type) {
	case nil:
		return ""
	case string:
		return v
	}
	b, err := json.Marshal(cur)
	if err != nil {
		return fmt.Sprint(cur)
	}
	return string(b)
}
