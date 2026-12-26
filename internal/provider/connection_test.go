package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

func checkLost(t *testing.T, driver, wire string, want bool) agent.Result {
	t.Helper()
	out, err := script(wire).run(t, driver, request(), agent.Hooks{})
	if err == nil || errors.Is(err, agent.ErrConnectionLost) != want {
		t.Fatalf("lost=%v, err=%v\n%s", !want, err, wire)
	}
	if want && (err.Error() != driver+": connection to the provider was lost" || out.Usage.Limit != nil) {
		t.Fatal(err, out)
	}
	return out
}

// Shapes recorded from claude 2.1.354 against unreachable and fake servers.
func TestClaudeConnectionLoss(t *testing.T) {
	const retry = `{"type":"system","subtype":"api_retry","attempt":1,"max_retries":2,"error_status":null,"error":"unknown"}`
	fail := func(reason, fields, text string) string {
		return fmt.Sprintf(`{"type":"assistant","error":%s,"is_api_error_message":true%s,"message":{"model":"<synthetic>","content":[{"type":"text","text":%s}]}}`, jsonText(reason), fields, jsonText(text)) +
			fmt.Sprintf(`{"type":"result","subtype":"success","is_error":true%s,"result":%s}`, fields, jsonText(text))
	}
	for _, tt := range []struct{ reason, fields, text string }{
		{"server_error", `,"api_error":"connection_failed"`, "API Error: Can't reach the API server (ENOTFOUND)"},
		{"server_error", `,"api_error_status":null,"api_error":"connection_failed"`, "API Error: Connection refused (ECONNREFUSED)"},
		{"server_error", `,"api_error":"request_timeout"`, "Request timed out."},
		{"server_error", `,"api_error_status":null`, "API Error: Unable to connect to API (EPROTO)"},
	} {
		wire := claudeOpen + retry + claudeStart + claudeDelta("text", "partial") + claudeRetry + fail(tt.reason, tt.fields, tt.text)
		if out := checkLost(t, "claude", wire, true); out.Text != "partial" || out.Usage.Model != "" {
			t.Fatal("replayed a diagnostic", out)
		}
	}
	for _, tt := range []struct{ reason, fields, text string }{
		{"authentication_failed", `,"api_error_status":401`, "Failed to authenticate. API Error: 401"},
		{"authentication_failed", `,"api_error_status":403,"api_error":"request_forbidden"`, "API Error: 403"},
		{"unknown", `,"api_error_status":400`, "API Error: 400"},
		{"rate_limit", `,"api_error_status":429`, "API Error: Request rejected (429)"},
		{"server_error", `,"api_error_status":500`, "API Error: 500 connection_failed"},
		{"server_error", `,"api_error_status":529`, "API Error: 529 Unable to connect to API (ECONNREFUSED)"},
		{"server_error", `,"api_error_status":502,"api_error":"connection_failed"`, "API Error: 502"},
		// Waiting does not repair a certificate.
		{"server_error", `,"api_error":"tls_untrusted_ca"`, "API Error: Unable to connect to API: Self-signed certificate detected"},
		{"server_error", `,"api_error":"tls_cert_invalid"`, "API Error: Unable to connect to API: SSL certificate has expired"},
		{"unknown", `,"api_error":"unexpected_response"`, "API Error: Unable to connect to API (odd)"},
	} {
		checkLost(t, "claude", claudeOpen+retry+fail(tt.reason, tt.fields, tt.text), false)
	}
	const quote = "API Error: Unable to connect to API (ECONNREFUSED)"
	failed := `{"type":"result","subtype":"success","is_error":true,"result":` + jsonText(quote) + `}`
	checkLost(t, "claude", claudeOpen+retry+claudeBlock("text", quote)+failed, false)
	subagent := strings.Replace(fail("server_error", `,"api_error":"connection_failed"`, quote), `"error"`, `"parent_tool_use_id":"child","error"`, 1)
	subagent, _, _ = strings.Cut(subagent, `{"type":"result"`)
	checkLost(t, "claude", claudeOpen+subagent+failed, false)
	// Internal retries that recover do not fail the run.
	out, err := script(claudeOpen+retry+claudeBlock("text", quote)+claudeDone(quote)).run(t, "claude", request(), agent.Hooks{})
	if err != nil || out.Text != quote {
		t.Fatal(out, err)
	}
}

func TestCodexConnectionLoss(t *testing.T) {
	const init = `{"id":1,"result":{}}{"id":2,"result":{"thread":{"id":"n"}}}{"id":3,"result":{"turn":{"id":"t"}}}`
	const waiting = `{"method":"error","params":{"threadId":"n","turnId":"t","willRetry":true,"error":{"message":"Reconnecting... waiting for network","codexErrorInfo":{"responseStreamDisconnected":{"httpStatusCode":null}}}}}`
	const quoted = `{"method":"item/completed","params":{"threadId":"n","turnId":"t","item":{"id":"a","type":"agentMessage","text":"stream disconnected before completion: error sending request"}}}`
	const done = `{"method":"turn/completed","params":{"threadId":"n","turn":{"id":"t","status":"%s","error":%s}}}`
	failure := func(info, message string) string {
		return fmt.Sprintf(`{"message":%s,"codexErrorInfo":%s}`, jsonText(message), info)
	}
	const cut = "stream disconnected before completion: "
	const none = `{"responseStreamDisconnected":{"httpStatusCode":null}}`
	for _, tt := range []struct {
		info, message string
		lost          bool
	}{
		{`{"httpConnectionFailed":{"httpStatusCode":null}}`, "", true},
		{`{"responseStreamConnectionFailed":{}}`, "", true},
		{none, "", true},
		{`{"responseTooManyFailedAttempts":{"httpStatusCode":null}}`, "", true},
		{`"other"`, cut + "error sending request", true},
		{`"other"`, cut + "Transport error: network error: error decoding response body", true},
		{`"other"`, cut + "idle timeout waiting for SSE", true},
		{`"other"`, cut + "stream closed before response.completed", true},
		{`"other"`, cut + "the server had an error sending request data", false},
		{`"other"`, "tool said: " + cut + "error sending request", false},
		{`"internalServerError"`, cut + "error sending request", false},
		{`"serverOverloaded"`, "", false},
		{`"unauthorized"`, "", false},
		{`"badRequest"`, "", false},
		{`null`, cut + "error sending request", false},
		{`[]`, "", false},
		{`{"activeTurnNotSteerable":{"turnKind":"review"}}`, "", false},
		{`{"httpConnectionFailed":{},"no":{}}`, "", false},
		{`{"httpConnectionFailed":{"httpStatusCode":401}}`, "", false},
		{`{"responseStreamDisconnected":{"httpStatusCode":503}}`, "", false},
		{`{"responseTooManyFailedAttempts":{"httpStatusCode":429}}`, "", false},
	} {
		body := failure(tt.info, tt.message)
		checkLost(t, "codex", init+waiting+quoted+fmt.Sprintf(done, "failed", body), tt.lost)
		notice := strings.Replace(waiting, failure(none, "Reconnecting... waiting for network"), body, 1)
		notice = strings.Replace(notice, `"willRetry":true`, `"willRetry":false`, 1)
		checkLost(t, "codex", init+notice+fmt.Sprintf(done, "failed", "null"), tt.lost)
	}
	checkLost(t, "codex", init+waiting+fmt.Sprintf(done, "failed", "null"), false)
	checkLost(t, "codex", init+fmt.Sprintf(done, "interrupted", failure(none, "")), false)
	if _, err := script(init+waiting+waiting+fmt.Sprintf(done, "completed", "null")).run(t, "codex", request(), agent.Hooks{}); err != nil {
		t.Fatal("failed during an internal retry", err)
	}
}

func TestPiConnectionLoss(t *testing.T) {
	const start = `{"type":"response","id":"state","success":true}{"type":"response","id":"turn","success":true}`
	const end = `{"type":"agent_settled"}`
	message := func(reason, text, failure string) string {
		return fmt.Sprintf(`{"type":"message_end","message":{"role":"assistant","stopReason":"%s","content":[{"type":"text","text":%s}],"errorMessage":%s}}`, reason, jsonText(text), jsonText(failure))
	}
	for text, lost := range map[string]bool{
		"Connection error.":                             true,
		"Connection error.: getaddrinfo ENOTFOUND host": true,
		"fetch failed: read ECONNRESET":                 true,
		"terminated":                                    true,
		"terminated: other side closed":                 true,
		"terminated by policy":                          false,
		"500 fetch failed":                              false,
		`401 {"message":"Connection error."}`:           false,
		"":                                              false,
	} {
		checkLost(t, "pi", start+message("error", "", text)+end, lost)
	}
	const known = "Connection error."
	checkLost(t, "pi", start+message("error", known, "500 busy")+end, false)
	checkLost(t, "pi", start+message("aborted", "", known)+end, false)
	checkLost(t, "pi", start+message("error", "", known)+`{"type":"agent_settled","aborted":true}`, false)
	if _, err := script(start+message("error", "", known)+message("stop", "ok", "")+end).run(t, "pi", request(), agent.Hooks{}); err != nil {
		t.Fatal("failed after an internal retry recovered", err)
	}
	partial := `{"type":"message_start","message":{"role":"assistant"}}{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"half"}}`
	empty := `{"type":"message_end","message":{"role":"assistant","stopReason":"error","content":[],"errorMessage":"Connection error."}}`
	if out := checkLost(t, "pi", start+partial+empty+end, true); out.Text != "half" {
		t.Fatal("lost the partial reply", out.Text)
	}
	if out, err := script(start+partial+empty+message("stop", "whole", "")+end).run(t, "pi", request(), agent.Hooks{}); err != nil || out.Text != "whole" {
		t.Fatal("kept text that a retry replaced", out.Text, err)
	}
	// Whatever ends the turn, the user keeps the text that was on the screen.
	retried := `{"type":"message_start","message":{"role":"assistant"}}`
	for name, tail := range map[string]string{
		"aborted":            strings.Replace(empty, `"error"`, `"aborted"`, 1) + end,
		"aborted turn":       empty + `{"type":"agent_settled","aborted":true}`,
		"server error":       strings.Replace(empty, "Connection error.", "500 busy", 1) + end,
		"rate limit":         strings.Replace(empty, "Connection error.", "429 busy", 1) + end,
		"exited":             empty,
		"retry without text": empty + retried + empty + end,
	} {
		if out, err := script(start+partial+tail).run(t, "pi", request(), agent.Hooks{}); err == nil || out.Text != "half" {
			t.Errorf("%s: %q %v", name, out.Text, err)
		}
	}
	other := strings.Replace(partial, "half", "other", 1)
	for _, tail := range []string{"", empty + end} {
		if out, err := script(start+partial+empty+other+tail).run(t, "pi", request(), agent.Hooks{}); err == nil || out.Text != "other" {
			t.Errorf("mixed two attempts: %q %v", out.Text, err)
		}
	}
	if piLost(json.RawMessage(`{"message":"Connection error."}`)) || piLost(nil) {
		t.Fatal("unknown error shape")
	}
}

// Claude Code reports an API error as a message of a model that does not exist.
func TestClaudeErrorKeepsTheModel(t *testing.T) {
	wire := claudeOpen + claudeStart +
		`{"type":"assistant","message":{"model":"claude-opus","content":[{"type":"text","text":"working"}]}}` +
		`{"type":"assistant","error":"server_error","message":{"model":"<synthetic>","content":[{"type":"text","text":"API Error: 500"}]}}` +
		`{"type":"result","subtype":"success","is_error":true,"api_error_status":500,"result":"API Error: 500"}`
	if out := checkLost(t, "claude", wire, false); out.Usage.Model != "claude-opus" {
		t.Fatal(out.Usage.Model)
	}
}
