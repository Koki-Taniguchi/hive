package provider

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

func TestKnownRateSignatures(t *testing.T) {
	for _, s := range []string{`"429"`, `"429: busy"`, `"  HTTP 429 private "`, `"HTTP/2 429"`, `"HTTP/1.1 429 Busy"`, `"HTTP error 429"`, `"rate_limit"`, `"rate_limit_error"`, `"rateLimitExceeded"`, `{"code":429}`, `{"status":429}`, `{"statusCode":429}`, `{"httpStatusCode":429}`} {
		if !http429(json.RawMessage(s)) {
			t.Fatal(s)
		}
	}
	for _, s := range []string{"", "null", "429", `"HTTP/1.1 4291"`, `"HTTP HTTP 429"`, `"HTTP HTTP/1.1 429"`, `"HTTP error HTTP 429"`, `"HTTP/1.1 HTTP/2 429"`, `"4292 private"`, `"HTTP 503"`, `"busy 429"`, `"rate_limit_event"`, `{"code":428}`, `{"x":429}`, `{"statusCode":"429"}`, `"RESOURCE_EXHAUSTED"`} {
		if http429(json.RawMessage(s)) {
			t.Fatal(s)
		}
	}
}
func TestOnlyPromptFailuresBecomeLimits(t *testing.T) {
	const a = `{"id":1,"result":{"protocolVersion":1}}`
	const ready = `{"id":2,"result":{"sessionId":"native"}}`
	const codex = `{"id":1,"result":{}}{"id":2,"result":{"thread":{"id":"n"}}}`
	for _, body := range []string{`"code":429`, `"code":-32603,"data":{"httpStatusCode":429}`, `"code":-32000,"message":"HTTP 429 private"`} {
		e := `{"id":3,"error":{` + body + `}}`
		checkStop(t, "agy", a+ready+e, agent.RateLimit)
		checkStop(t, "codex", codex+e, agent.RateLimit)
		checkStop(t, "agy", a+strings.Replace(e, `"id":3`, `"id":2`, 1), "")
	}
	checkStop(t, "agy", a+ready+`{"id":3,"error":{"code":-32000,"message":"server saw 429"}}`, "")
}
func TestPiOnlyCountsFinalFailure(t *testing.T) {
	const state = `{"type":"response","id":"state","success":true}`
	const start = state + `{"type":"response","id":"turn","success":true}`
	const rejected = `{"type":"response","id":"turn","success":false,"error":"HTTP 429 private"}`
	const limit = `{"type":"message_end","message":{"role":"assistant","stopReason":"error","errorMessage":"429: private"}}`
	const end = `{"type":"agent_settled"}`
	checkStop(t, "pi", state+rejected, agent.RateLimit)
	checkStop(t, "pi", start+limit+end, agent.RateLimit)
	checkStop(t, "pi", rejected, "")
	checkStop(t, "pi", start+limit+`{"type":"agent_settled","aborted":true}`, "")
	checkStop(t, "pi", start+limit+`{"type":"message_end","message":{"role":"assistant","stopReason":"stop"}}`+end, "")
	checkStop(t, "pi", start+strings.Replace(limit, `"error"`, `"aborted"`, 1)+end, "")
	checkStop(t, "pi", start+strings.Replace(limit, `"assistant"`, `"user"`, 1)+end, "")
	checkStop(t, "pi", start+strings.Replace(limit, `"429: private"`, `"unknown"`, 1)+end, "")
}
