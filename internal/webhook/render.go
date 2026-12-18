package webhook

import (
	"fmt"
	"strings"
	"unicode"
)

const (
	dataOpen  = "<webhook_data>"
	dataClose = "</webhook_data>"
)

// Backslash is escaped too, so "\$" in a payload cannot become an active "$".
// XML escaping leaves no '<' in the value, so no spelling of a closing tag
// can end the wrapper.
var escaper = strings.NewReplacer(`\`, `\\`, "$", `\$`, "@", `\@`, "&", "&amp;", "<", "&lt;", ">", "&gt;")

// SanitizeValue wraps an untrusted value in <webhook_data> tags (NFR-08). It
// drops control and bidi characters except newline and tab, and escapes '$',
// '@' and a '/' that starts a line after optional blanks, so the value cannot
// invoke a skill, a mention or a slash command.
func SanitizeValue(raw string) string {
	raw = strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r)) {
			return -1
		}
		return r
	}, raw)
	lines := strings.Split(escaper.Replace(raw), "\n")
	for i, line := range lines {
		if rest := strings.TrimLeft(line, " \t"); strings.HasPrefix(rest, "/") {
			lines[i] = line[:len(line)-len(rest)] + `\` + rest
		}
	}
	return dataOpen + strings.Join(lines, "\n") + dataClose
}

// RenderPrompt replaces each {{path}} with the sanitized payload value.
// {{event}} is the event type and {{payload}} the whole payload as JSON.
// A missing value renders as an empty wrapper. A "{{" without a closing "}}"
// before the next "{{" stays literal. Inserted values are never scanned for
// placeholders again.
func RenderPrompt(tmpl string, eventType string, payload any) string {
	parts := strings.Split(tmpl, "{{")
	var b strings.Builder
	b.WriteString(parts[0])
	for _, part := range parts[1:] {
		name, after, ok := strings.Cut(part, "}}")
		if !ok {
			b.WriteString("{{" + part)
			continue
		}
		b.WriteString(SanitizeValue(lookup(strings.TrimSpace(name), eventType, payload)))
		b.WriteString(after)
	}
	return b.String()
}

func lookup(name, eventType string, payload any) string {
	var v string
	switch name {
	case "event":
		v = eventType
	case "payload":
		v, _ = text(payload)
	default:
		v, _ = ExtractPath(payload, name)
	}
	return v
}

// RenderBatchPrompt renders the template once per coalesced delivery, oldest
// first. A single delivery renders exactly like RenderPrompt.
func RenderBatchPrompt(tmpl string, items []BatchItem) string {
	switch len(items) {
	case 0:
		return ""
	case 1:
		return RenderPrompt(tmpl, items[0].EventType, items[0].Payload)
	}
	parts := make([]string, len(items))
	for i, item := range items {
		parts[i] = fmt.Sprintf("Delivery %d of %d:\n%s", i+1, len(items), RenderPrompt(tmpl, item.EventType, item.Payload))
	}
	return fmt.Sprintf("%d webhook deliveries were coalesced, oldest first.\n\n", len(items)) + strings.Join(parts, "\n\n")
}
