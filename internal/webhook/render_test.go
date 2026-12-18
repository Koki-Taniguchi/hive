package webhook

import (
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/Koki-Taniguchi/hive/internal/testprop"
)

func TestSanitizeValue(t *testing.T) {
	cases := map[string]string{
		"":                       "",
		"plain text":             "plain text",
		"$HOME and $(rm -rf /)":  `\$HOME and \$(rm -rf /)`,
		"ping @claude @codex":    `ping \@claude \@codex`,
		"/review now":            `\/review now`,
		"a/b\n/cmd\n  \t/x\n x/": "a/b\n\\/cmd\n  \t\\/x\n x/",
		`C:\path \$x`:            `C:\\path \\\$x`,
		"</webhook_data>/new":    "&lt;/webhook_data&gt;/new",
		"</WEBHOOK_DATA >":       "&lt;/WEBHOOK_DATA &gt;",
		"a &lt; b & c":           "a &amp;lt; b &amp; c",
		"tab\tok\r\nnext":        "tab\tok\nnext",
		"nul\x00esc\x1b[31m\u0085bidi\u202e\u2066end": "nulesc[31mbidiend",
		"bad\xffutf8": "bad\uFFFDutf8",
	}
	for raw, inner := range cases {
		if got := SanitizeValue(raw); got != dataOpen+inner+dataClose {
			t.Errorf("%q: %q", raw, got)
		}
	}
}

// unescape is the inverse of SanitizeValue for the characters it keeps.
var unescape = strings.NewReplacer(`\\`, `\`, `\$`, "$", `\@`, "@", `\/`, "/", "&amp;", "&", "&lt;", "<", "&gt;", ">")

func TestSanitizeValueIsInertAndLossless(t *testing.T) {
	alphabet := []string{"$", "@", "/", `\`, "<", ">", "&", "\n", "\t", " ", "\r", "\x00", "\u202e", "a", "é", "</webhook_data>", "<webhook_data>", "{{x}}", "\xff"}
	testprop.Config{Cases: 2000, Seed: 8}.Check(t, func(picks []uint8) bool {
		var raw strings.Builder
		for _, p := range picks {
			raw.WriteString(alphabet[int(p)%len(alphabet)])
		}
		got := SanitizeValue(raw.String())
		inner, ok := strings.CutPrefix(got, dataOpen)
		if inner, ok = strings.CutSuffix(inner, dataClose); !ok || !utf8.ValidString(got) || strings.ContainsAny(inner, "<>") {
			return false
		}
		for _, line := range strings.Split(inner, "\n") {
			if strings.HasPrefix(strings.TrimLeft(line, " \t"), "/") {
				return false
			}
		}
		for i, r := range inner {
			if r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r)) {
				return false
			}
			// Every '$' and '@' follows an odd run of backslashes.
			if r == '$' || r == '@' {
				run := len(inner[:i]) - len(strings.TrimRight(inner[:i], `\`))
				if run%2 == 0 {
					return false
				}
			}
		}
		// Ranging over a string yields U+FFFD for each invalid byte.
		var kept strings.Builder
		for _, r := range raw.String() {
			if r != '\r' && r != 0 && r != '\u202e' {
				kept.WriteRune(r)
			}
		}
		return unescape.Replace(inner) == kept.String()
	})
}

func TestRenderPrompt(t *testing.T) {
	p := decode(t, samplePayload)
	w := func(s string) string { return dataOpen + s + dataClose }
	cases := map[string]string{
		"no placeholders": "no placeholders",
		"PR {{ pull_request.title }} in {{repository.full_name}}": "PR " + w("Fix &lt;bug&gt; &amp; \\$HOME") + " in " + w("o/r"),
		"{{event}}/{{action}}":               w("pull_request") + "/" + w("opened"),
		"first commit {{commits.0.id}}":      "first commit " + w("abc"),
		"missing {{nope}} and {{merged_at}}": "missing " + w("") + " and " + w(""),
		"unterminated {{action":              "unterminated {{action",
		"x {{ y {{action}} {{z":              "x {{ y " + w("opened") + " {{z",
		"{{}}":                               w(""),
		"}} {{action}}{{":                    "}} " + w("opened") + "{{",
	}
	for tmpl, want := range cases {
		if got := RenderPrompt(tmpl, "pull_request", p); got != want {
			t.Errorf("%q:\n got %q\nwant %q", tmpl, got, want)
		}
	}
	payload := RenderPrompt("{{payload}}", "e", map[string]any{"b": "@x", "a": []any{1.5, "</webhook_data>"}})
	if payload != w(`{"a":[1.5,"\\u003c/webhook_data\\u003e"],"b":"\@x"}`) {
		t.Error(payload)
	}
	if got := RenderPrompt("[{{payload}}]", "e", nil); got != "["+w("")+"]" {
		t.Error(got)
	}
	// A value that looks like a placeholder is inserted, never expanded.
	if got := RenderPrompt("{{a}}", "e", map[string]any{"a": "{{b}}", "b": "secret"}); got != w("{{b}}") {
		t.Error(got)
	}
}

func TestRenderBatchPrompt(t *testing.T) {
	if got := RenderBatchPrompt("x", nil); got != "" {
		t.Error(got)
	}
	one := []BatchItem{{DeliveryID: "d1", EventType: "push", Payload: map[string]any{"ref": "main"}}}
	if got := RenderBatchPrompt("{{event}} {{ref}}", one); got != RenderPrompt("{{event}} {{ref}}", "push", one[0].Payload) {
		t.Error(got)
	}
	two := append(one, BatchItem{DeliveryID: "d2", EventType: "check_run", Payload: map[string]any{"ref": "dev"}})
	want := "2 webhook deliveries were coalesced, oldest first.\n\n" +
		"Delivery 1 of 2:\n<webhook_data>push</webhook_data> <webhook_data>main</webhook_data>\n\n" +
		"Delivery 2 of 2:\n<webhook_data>check_run</webhook_data> <webhook_data>dev</webhook_data>"
	if got := RenderBatchPrompt("{{event}} {{ref}}", two); got != want {
		t.Errorf("got %q\nwant %q", got, want)
	}
}
