package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/testprop"
)

func checkStop(t *testing.T, driver, wire string, want agent.LimitKind) agent.Result {
	t.Helper()
	f := script(wire)
	r, e := f.run(t, driver, request(), agent.Hooks{})
	var typed *agent.StopLimit
	ok := errors.As(e, &typed)
	if ok != (want != "") || r.Usage.Limit != typed || ok && (typed.Kind != want || strings.Contains(typed.Error(), "private")) {
		t.Fatal(r, typed, e)
	}
	if raw, _ := json.Marshal(r); strings.Contains(string(raw), "private") {
		t.Fatal("included provider diagnostics")
	}
	return r
}

func TestNonExhaustedQuotaDoesNotHideALaterExhaustedWindow(t *testing.T) {
	out := answer{}
	out.Usage.Limits = []agent.Quota{{Name: "spare", UsedPercent: 99.999}, {Name: "session", UsedPercent: 100}, {Name: "week", UsedPercent: 105}}
	err := out.limited(agent.UsageLimit, nil)
	stop := out.Usage.Limit
	if stop == nil || err != stop || len(stop.Windows) != 2 || stop.Windows[0].Name != "session" || stop.Windows[1].Name != "week" {
		t.Fatal(stop, err)
	}
}

func TestCodexLimitsAreScopedToFailedTurn(t *testing.T) {
	const init = `{"id":1,"result":{}}{"id":2,"result":{"thread":{"id":"n"}}}{"id":3,"result":{"turn":{"id":"t"}}}
 {"method":"account/rateLimits/updated","params":{"rateLimits":{"limitId":"kit","primary":{"usedPercent":100,"windowDurationMins":300,"resetsAt":2100000000},"secondary":{"usedPercent":99.999,"windowDurationMins":10080,"resetsAt":2120000000}}}}`
	const fail = `{"method":"turn/completed","params":{"threadId":"n","turn":{"id":"t","status":"failed"}}}`
	const done = `{"method":"turn/completed","params":{"threadId":"n","turn":{"id":"t","status":"failed","error":{"message":"private","codexErrorInfo":%s}}}}`
	for raw, k := range map[string]agent.LimitKind{
		`"rateLimitExceeded"`: agent.RateLimit, `"usageLimitExceeded"`: agent.UsageLimit,
		`"sessionBudgetExceeded"`: agent.SessionBudget, `"apiKeySpendLimitExceeded"`: agent.SpendLimit,
		`"organizationSpendLimitExceeded"`: agent.SpendLimit, `"gatewaySpendLimitExceeded"`: agent.SpendLimit, `"projectSpendLimitExceeded"`: agent.SpendLimit,
		`"contextWindowExceeded"`: "", `"tooManyDenials"`: "", `"rate_limit"`: "", `null`: "", `{}`: "", `[]`: "",
		`{"no":{"httpStatusCode":429}}`: "", `{"httpConnectionFailed":{"httpStatusCode":429},"no":{}}`: "",
	} {
		r := checkStop(t, "codex", init+fmt.Sprintf(done, raw), k)
		if k == agent.UsageLimit || k == agent.RateLimit {
			wins := r.Usage.Limit.Windows
			if len(wins) != 1 || wins[0].Name != "kit/5h" || wins[0].ResetsAt == nil || wins[0].ResetsAt.Unix() != 2100000000 {
				t.Fatal(wins)
			}
		} else if k != "" && len(r.Usage.Limit.Windows) > 0 {
			t.Fatal("spend and time limits conflated")
		}
	}
	for _, variant := range []string{"responseStreamDisconnected", "responseStreamConnectionFailed", "httpConnectionFailed", "responseTooManyFailedAttempts"} {
		for _, code := range []int{428, 429, 430, 503} {
			var kind agent.LimitKind
			if code == 429 {
				kind = agent.RateLimit
			}
			checkStop(t, "codex", init+fmt.Sprintf(done, fmt.Sprintf(`{"%s":{"httpStatusCode":%d}}`, variant, code)), kind)
		}
	}
	const notice = `{"method":"error","params":{"threadId":"n","turnId":"t","willRetry":false,"error":{"message":"private","codexErrorInfo":"usageLimitExceeded"}}}`
	checkStop(t, "codex", init+notice+fail, agent.UsageLimit)
	checkStop(t, "codex", init+notice+fmt.Sprintf(done, `"serverOverloaded"`), "")
	for _, p := range [][2]string{{"false", "true"}, {"willRetry", "missing"}, {"threadId", "none"}, {"turnId", "none"}, {"usageLimitExceeded", "other"}, {"failed", "interrupted"}, {"failed", "completed"}} {
		checkStop(t, "codex", init+strings.Replace(notice+fail, p[0], p[1], 1), "")
	}
}

func TestClaudeLimitsUseErrorsAndDefinitiveRejections(t *testing.T) {
	const init = `{"type":"control_response","response":{"request_id":"init","subtype":"success"}}`
	const event = `{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","rateLimitType":"five_hour","resetsAt":2100000000,"unifiedWindows":{"five_hour":{"utilization":1,"resetsAt":2100000012},"weekly":{"utilization":1.01}}}}`
	const assistant = `{"type":"assistant","error":"rate_limit","message":{"content":[]}}`
	const fail = `{"type":"result","subtype":"success","is_error":true,"result":"private"}`
	checkStop(t, "claude", init+strings.Replace(assistant, `"content":[]`, `"content":[{"type":"text","text":"private account link"}]`, 1)+fail, agent.RateLimit)
	out := checkStop(t, "claude", init+event+assistant+fail, agent.RateLimit)
	w := out.Usage.Limit.Windows
	if len(w) != 2 || w[0].Name != "five_hour" || w[0].ResetsAt.Unix() != 2100000000 || w[1].Name != "weekly" || w[1].ResetsAt != nil {
		t.Fatal(w)
	}
	if v := checkStop(t, "claude", init+assistant+fail, agent.RateLimit); len(v.Usage.Limit.Windows) != 0 {
		t.Fatal(v)
	}
	out = checkStop(t, "claude", init+strings.Replace(event, "2100000000", "-1", 1)+fail, agent.RateLimit)
	if out.Usage.Limit.Windows[0].ResetsAt.Unix() != 2100000012 {
		t.Fatal(out)
	}
	for _, status := range []string{"allowed", "allowed_warning"} {
		checkStop(t, "claude", init+event+strings.Replace(event, "rejected", status, 1)+fail, "")
	}
	checkStop(t, "claude", init+event+`{"type":"result","subtype":"success"}`, "")
	checkStop(t, "claude", init+event+strings.Replace(assistant, "rate_limit", "server_error", 1)+fail, "")
	checkStop(t, "claude", init+event+`{"type":"assistant","message":{"content":[]}}`+fail, agent.RateLimit)
	checkStop(t, "claude", init+strings.Replace(assistant, `"error"`, `"parent_tool_use_id":"child","error"`, 1)+fail, "")
	checkStop(t, "claude", init+strings.Replace(event, `"type"`, `"parent_tool_use_id":"child","type"`, 1)+fail, "")
	checkStop(t, "claude", event+init+fail, "")
	out = checkStop(t, "claude", init+`{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","rateLimitType":"bad\nname"}}`+fail, agent.RateLimit)
	if len(out.Usage.Limit.Windows) != 0 {
		t.Fatal(out)
	}
}

func TestAgyZeroWorkQuotaDenialConvertedToStopLimit(t *testing.T) {
	const init = `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}{"jsonrpc":"2.0","id":2,"result":{"sessionId":"s1"}}`
	const endOK = `{"jsonrpc":"2.0","id":3,"result":{"stopReason":"end_turn"}}`
	chunk := func(text string) string {
		raw, _ := json.Marshal(text)
		return fmt.Sprintf(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":%s}}}}`, raw)
	}
	usage := func(used int) string {
		return fmt.Sprintf(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s1","update":{"sessionUpdate":"usage_update","used":%d,"size":1048576}}}`, used)
	}
	// Exact Antigravity quota pool exhausted banner with 0 context/tokens and no tools -> UsageLimit.
	r := checkStop(t, "agy", init+usage(0)+chunk("\n⚠ Quota pool exhausted. Contact your administrator to enable overages.\n")+endOK, agent.UsageLimit)
	if r.Text != "" {
		t.Fatalf("expected quota banner suppressed from reply text, got %q", r.Text)
	}
	// Rate limit banner with zero work -> RateLimit.
	checkStop(t, "agy", init+usage(0)+chunk("Rate limit exceeded. Try again later.")+endOK, agent.RateLimit)
	// Same text when context > 0 (normal model answer quoting the phrase) must NOT trigger a StopLimit.
	checkStop(t, "agy", init+usage(120)+chunk("The log showed: Quota pool exhausted.")+endOK, "")
	// Same text when tokens > 0 must NOT trigger a StopLimit.
	checkStop(t, "agy", init+chunk("Quota pool exhausted.")+`{"jsonrpc":"2.0","id":3,"result":{"stopReason":"end_turn","usage":{"totalTokens":42}}}`, "")
	// Same text after a tool call must NOT trigger a StopLimit.
	const tool = `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s1","update":{"sessionUpdate":"tool_call","toolCallId":"t1","title":"read","status":"completed"}}}`
	checkStop(t, "agy", init+tool+chunk("Quota pool exhausted.")+endOK, "")
	// Recorded from Antigravity 1.6.4: the quota can run out after some work.
	const reached = "\n⚠ Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 1h33m45s.\n"
	r = checkStop(t, "agy", init+usage(120)+tool+chunk("Checking the files.\n")+chunk(reached)+endOK, agent.UsageLimit)
	if r.Text != "Checking the files." {
		t.Fatalf("got %q", r.Text)
	}
	checkStop(t, "agy", init+usage(120)+tool+chunk("⚠ The tests fail.")+endOK, "")
	checkStop(t, "agy", init+usage(120)+chunk(reached)+`{"jsonrpc":"2.0","id":3,"result":{"stopReason":"end_turn","usage":{"totalTokens":42}}}`, "")
}

func TestResetEpochAndLabelProperty(t *testing.T) {
	if resetAt(nil) != nil {
		t.Fatal("invented reset")
	}
	check := func(n int64) bool {
		v := resetAt(&n)
		if n < 0 || n > 253402300799 {
			return v == nil
		}
		return v != nil && v.Unix() == n && v.Location() == time.UTC
	}
	for _, n := range []int64{-1, 0, 1, 253402300799, 253402300800} {
		if !check(n) {
			t.Fatal(n)
		}
	}
	testprop.Config{Cases: 2000}.Check(t, check)
	if validWindow("  ") || !validWindow(strings.Repeat("a", 256)) || validWindow(strings.Repeat("a", 257)) {
		t.Fatal("invalid window boundary")
	}
}
