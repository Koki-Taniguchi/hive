package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

func TestCodexQuotaAndMalformedNotifications(t *testing.T) {
	s := codexTurn{thread: "th", out: &answer{}, streamed: map[string]bool{}}
	notice := func(method, raw string) error { return s.notice(packet{Method: method, Params: json.RawMessage(raw)}) }
	if err := notice("new/version", "null"); err != nil {
		t.Fatal(err)
	}
	if err := notice("item/agentMessage/delta", `{"threadId":"th","delta":"not yet"}`); err != nil || s.out.body.Len() != 0 {
		t.Fatal(err)
	}
	for _, m := range []string{"account/rateLimits/updated", "item/completed"} {
		if err := notice(m, "null"); err == nil {
			t.Fatal(m)
		}
	}
	s.turn = "t"
	if err := notice("turn/completed", `{"threadId":"th","turn":{"id":"t"}}`); err == nil {
		t.Fatal("missing status")
	}
	const limits = "account/rateLimits/updated"
	if err := notice(limits, `{"rateLimits":{"primary":{"usedPercent":5,"windowDurationMins":71,"resetsAt":-1},"secondary":{}}}`); err != nil {
		t.Fatal(err)
	}
	usage := &s.out.Usage
	if len(usage.Limits) != 1 || usage.Limits[0].Name != "71min" || usage.Limits[0].ResetsAt != nil {
		t.Fatal(usage)
	}
	if err := notice(limits, `{"rateLimits":{"primary":{"usedPercent":9,"windowDurationMins":71,"resetsAt":7},"secondary":{"usedPercent":2,"resetsAt":253402300800}}}`); err != nil {
		t.Fatal(err)
	}
	if len(usage.Limits) != 2 || usage.Limits[0].UsedPercent != 9 || usage.Limits[0].ResetsAt.Unix() != 7 || usage.Limits[1].Name != "secondary" || usage.Limits[1].ResetsAt != nil {
		t.Fatal(usage)
	}
	usage.Limits = nil
	if err := notice(limits, `{"rateLimits":{"secondary":{"usedPercent":2,"resetsAt":253402300799}}}`); err != nil {
		t.Fatal(err)
	}
	if len(usage.Limits) != 1 || usage.Limits[0].ResetsAt == nil || usage.Limits[0].ResetsAt.String() != "9999-12-31 23:59:59 +0000 UTC" {
		t.Fatal(usage)
	}
	if err := notice(limits, `{"rateLimits":{"primary":{"usedPercent":0}}}`); err != nil || len(usage.Limits) != 2 || usage.Limits[1].Name != "primary" {
		t.Fatal(usage, err)
	}
	f := script(`{"id":1,"result":{}}{"id":2,"result":{"thread":{"id":"native"}}}{"id":3,"result":{"turn":{"id":"t"}}}`)
	if _, err := f.run(t, "codex", request(), agent.Hooks{}); !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
}

func TestClaudeSkipUnrelatedFramesAndRetainZeroUtilization(t *testing.T) {
	f := script(`
 {"type":"assistant","message":{"content":[{"type":"text","text":"earlier"}]}}
 {"type":"control_response","response":{"request_id":"different","subtype":"success"}}
 {"type":"control_response","response":{"request_id":"init","subtype":"success"}}
 {"type":"control_response","response":{"request_id":"init","subtype":"success"}}
 {"type":"rate_limit_event","rate_limit_info":{"rateLimitType":"b"}}
 {"type":"rate_limit_event","rate_limit_info":{"utilization":0.8}}
 {"type":"rate_limit_event","rate_limit_info":{"rateLimitType":"a","utilization":0.0,"resetsAt":0}}
 {"type":"assistant","message":{"content":[{"type":"tool_result","text":"hidden"}]}}
 {"type":"result","subtype":"success","result":"   ","usage":{"output_tokens":3}}
 `)
	out, err := f.run(t, "claude", request(), agent.Hooks{})
	if err != nil || out.Text != "" || len(f.sent) != 2 || out.Usage.Tokens != nil {
		t.Fatal(out, err, f.sent)
	}
	if len(out.Usage.Limits) != 1 || out.Usage.Limits[0].Name != "a" || out.Usage.Limits[0].UsedPercent != 0 || out.Usage.Limits[0].ResetsAt.Unix() != 0 {
		t.Fatal(out.Usage)
	}
	bad := script(`{"type":"control_response","response":{"request_id":"init","subtype":"success"}}{"type":"assistant","message":null}`)
	if _, err := bad.run(t, "claude", request(), agent.Hooks{}); err == nil || !strings.Contains(err.Error(), "malformed") {
		t.Fatal(err)
	}
}

func TestACPUpdatesOutsideTheRequestedMessage(t *testing.T) {
	const init = `{"id":1,"result":{"protocolVersion":1,"agentCapabilities":{"sessionCapabilities":{"resume":{}}}}}`
	r := request()
	r.ResumeID = "s"
	f := script(init + `{"id":2,"error":{"code":-9}}`)
	if _, err := f.run(t, "agy", r, agent.Hooks{}); err == nil || !strings.Contains(err.Error(), "session/resume") {
		t.Fatal(err)
	}
	const opened = init + `{"id":2,"result":{}}`
	for _, bad := range []string{`null`, `{"sessionId":"s","update":{"sessionUpdate":"agent_message_chunk","content":null}}`} {
		f = script(opened + `{"method":"session/update","params":` + bad + `}`)
		if _, err := f.run(t, "agy", r, agent.Hooks{}); err == nil || !strings.Contains(err.Error(), "malformed") {
			t.Fatal(err)
		}
	}
	r.Model = "M"
	f = script(opened + `
  {"id":3,"result":{}}
  {"method":"other/event","params":null}
  {"method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"image","text":"ignored"}}}}
  {"id":0,"method":"fs/read_text_file","params":{}}
  {"id":4,"result":{"stopReason":"end_turn"}}
 `)
	if got, err := f.run(t, "agy", r, agent.Hooks{}); err != nil || got.Text != "" {
		t.Fatal(got, err)
	}
	checkWire(t, f.sent[1:], `
 {"id":2,"jsonrpc":"2.0","method":"session/resume","params":{"cwd":"/workspace","sessionId":"s","mcpServers":[]}}
 {"id":3,"jsonrpc":"2.0","method":"session/set_model","params":{"sessionId":"s","modelId":"M"}}
 {"id":4,"jsonrpc":"2.0","method":"session/prompt","params":{"sessionId":"s","prompt":[{"type":"text","text":"offline probe"}]}}
 {"id":0,"jsonrpc":"2.0","error":{"code":-32601,"message":"unsupported client request"}}
 `)
}

func TestPiSettlesOnlyAfterPromptAndSumsMessages(t *testing.T) {
	f := script(`
 {"type":"agent_settled","aborted":true}
 {"type":"response","id":"state","success":true}
 {"type":"response","id":"turn","success":true}
 {"type":"message_end","message":{"role":"user","content":"not an assistant"}}
 {"type":"message_start","message":{"role":"assistant"}}
 {"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"ok"}],"usage":{"totalTokens":3}}}
 {"type":"message_start","message":{"role":"assistant"}}
 {"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"!"}}
 {"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"!"}],"usage":{"totalTokens":4}}}
 {"type":"agent_settled"}
 `)
	var chunks []string
	out, err := f.run(t, "pi", request(), agent.Hooks{Text: func(s string) { chunks = append(chunks, s) }})
	if err != nil || out.Text != "ok!" || *out.Usage.Tokens != 7 || !slices.Equal(chunks, []string{"ok", "!"}) {
		t.Fatal(out, err, chunks)
	}
}

func TestOversizedProviderText(t *testing.T) {
	const prefix = `{"type":"response","id":"state","success":true}`
	text := strings.Repeat("a", maxReply+1)
	// A final Pi message may replace streamed text. Exactly 1 MiB is valid.
	f := script(prefix + fmt.Sprintf(`
 {"type":"response","id":"turn","success":true}
 {"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":%q}]}}
 {"type":"agent_settled"}`, text[:1<<20]))
	if got, err := f.run(t, "pi", request(), agent.Hooks{}); err != nil || got.Text != text[:1<<20] {
		t.Fatal(len(got.Text), err)
	}
	for _, tc := range []struct{ name, script string }{
		{"pi", prefix + `{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":%q}}`},
		{"pi", prefix + `{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":%q}]}}`},
		{"claude", `{"type":"control_response","response":{"request_id":"init","subtype":"success"}}{"type":"assistant","message":{"content":[{"type":"text","text":%q}]}}`},
	} {
		f := script(fmt.Sprintf(tc.script, text))
		out, err := f.run(t, tc.name, request(), agent.Hooks{})
		if err == nil || errors.Is(err, io.EOF) || out.Text != "" {
			t.Fatal(tc.name, err)
		}
	}
}
func TestUnsubscribedRPCNotification(t *testing.T) {
	f := script(`{"method":"notice","params":{}}`)
	c := rpc{w: f}
	p, err := c.read()
	if err != nil || p.Method != "notice" || len(f.sent) != 0 {
		t.Fatal(p, err)
	}
	f = script(`{"id":0,"method":"unknown"}`)
	c.w = f
	if _, err := c.read(); err != nil {
		t.Fatal(err)
	}
	checkWire(t, f.sent, `{"id":0,"error":{"code":-32601,"message":"unsupported client request"}}`)
}
