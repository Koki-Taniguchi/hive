package provider

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

func TestCodexIgnoresReplayedTurnsAndRepeatedCompletions(t *testing.T) {
	f := script(`
	{"id":1,"result":{}}
	{"id":2,"result":{"thread":{"id":"s"}}}
	{"method":"turn/started","params":{"threadId":"s","turn":{"id":"old"}}}
	{"id":"a","method":"item/commandExecution/requestApproval","params":{"threadId":"s","turnId":"old","command":"old"}}
	{"method":"item/agentMessage/delta","params":{"threadId":"s","turnId":"old","itemId":"o","delta":"ignored"}}
	{"id":3,"result":{}}
	{"method":"turn/completed","params":{"threadId":"s","turn":{"id":"stale","status":"failed"}}}
	{"method":"turn/started","params":{"threadId":"s","turn":{"id":"current"}}}
	{"id":4,"result":{"turn":{"id":"current"}}}
	{"method":"turn/started","params":{"threadId":"s","turn":{"id":"other"}}}
	{"method":"item/agentMessage/delta","params":{"threadId":"s","turnId":"current","itemId":"s","delta":"part"}}
	{"method":"item/agentMessage/delta","params":{"threadId":"s","turnId":"current","itemId":"s","delta":"ial"}}
	{"method":"item/completed","params":{"threadId":"s","turnId":"current","item":{"type":"agentMessage","id":"s","text":"partial"}}}
	{"method":"item/completed","params":{"threadId":"s","turnId":"current","item":{"type":"reasoning","id":"r","text":"hidden"}}}
	{"method":"item/completed","params":{"threadId":"s","turnId":"current","item":{"type":"agentMessage","id":"f","text":"!"}}}
	{"method":"item/completed","params":{"threadId":"s","turnId":"current","item":{"type":"agentMessage","id":"f","text":"!"}}}
	{"method":"turn/completed","params":{"threadId":"s","turn":{"id":"current","status":"completed"}}}
	`)
	r := request()
	r.Context = "previous history"
	var chunks []string
	h := agent.Hooks{
		Confirm: func(a agent.Approval) agent.Decision { t.Fatal("stale request", a); return agent.Decision{Allow: true} },
		Text:    func(s string) { chunks = append(chunks, s) },
	}
	out, err := f.run(t, "codex", r, h)
	if err != nil || out.Text != "partial!" || strings.Join(chunks, "/") != "part/ial/!" || len(f.sent) != 6 {
		t.Fatal(out, chunks, err, f.sent)
	}
	checkWire(t, f.sent[4:5], `{"id":"a","result":{"decision":"decline"}}`)
}

func TestCodexRequiresConsistentIdentities(t *testing.T) {
	const open = `{"id":1,"result":{}}`
	for _, tc := range []struct{ input, reason string }{
		{`{"id":2,"result":{"thread":{}}}`, "different thread"},
		{`{"id":2,"result":{"thread":{"id":"s"}}}
		{"method":"turn/started","params":{"threadId":"s","turn":{"id":"before"}}}
		{"id":3,"result":{"turn":{"id":"after"}}}`, "identity mismatch"},
	} {
		f := script(open + tc.input)
		if _, err := f.run(t, "codex", request(), agent.Hooks{}); err == nil || !strings.Contains(err.Error(), tc.reason) {
			t.Fatal(err)
		}
	}
	for _, pair := range [][2]string{{"", "t"}, {"s", ""}, {"", ""}} {
		s := codexTurn{thread: pair[0], turn: pair[1], hooks: agent.Hooks{Confirm: func(a agent.Approval) agent.Decision { t.Fatal(a); return agent.Decision{Allow: true} }}}
		params, _ := json.Marshal(object{"threadId": s.thread, "turnId": s.turn, "command": "pwd"})
		x, ok := s.approval(packet{Method: "item/commandExecution/requestApproval", Params: params})
		if !ok || x.(object)["decision"] != "decline" {
			t.Fatal(pair, x)
		}
	}
}

func TestPiRejectsOutOfOrderResponses(t *testing.T) {
	const state = `{"type":"response","id":"state","success":true}`
	const turn = `{"type":"response","id":"turn","success":true}`
	const end = `{"type":"agent_settled"}`
	for _, tc := range []struct{ input, reason string }{
		{turn + state + end, "rejected prompt"},
		{state + state + turn + end, "get_state failed"},
		{state + turn + `{"type":"message_end","message":{"role":"assistant","stopReason":"aborted"}}` + end, "aborted"},
	} {
		f := script(tc.input)
		if _, err := f.run(t, "pi", request(), agent.Hooks{}); err == nil || !strings.Contains(err.Error(), tc.reason) {
			t.Fatal(err)
		}
	}
}

func TestClaudeQuotaOrderAndPartialMetrics(t *testing.T) {
	f := script(`
 {"type":"control_response","response":{"request_id":"init","subtype":"success"}}
 {"type":"rate_limit_event","rate_limit_info":{"unifiedWindows":{"z":{"utilization":0.2},"week":{"utilization":0.5},"missing":{},"b":{"utilization":0.4},"a":{"utilization":0.1}}}}
 {"type":"result","subtype":"success","usage":{"input_tokens":7}}
 `)
	out, err := f.run(t, "claude", request(), agent.Hooks{})
	if err != nil || out.Usage.Tokens != nil {
		t.Fatal(err, out.Usage)
	}
	var names []string
	for _, q := range out.Usage.Limits {
		names = append(names, q.Name)
	}
	if strings.Join(names, ",") != "a,b,week,z" {
		t.Fatal(names)
	}
}

func TestPiStreamsOnlyCurrentText(t *testing.T) {
	f := script(`
	{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"stale"}}
	{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"old"}]}}
	{"type":"response","id":"state","success":true}
	{"type":"response","id":"turn","success":true}
	{"type":"message_start","message":{"role":"assistant"}}
	{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"one"}}
	{"type":"message_end","message":{"role":"assistant"}}
	{"type":"message_start","message":{"role":"assistant"}}
	{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","delta":"hidden"}}
	{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"tw"}}
	{"type":"message_start","message":{"role":"user"}}
	{"type":"message_end","message":{"role":"assistant","content":[{"type":"thinking","text":"private"},{"type":"text","text":"two"}]}}
	{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"!"}]}}
	{"type":"agent_settled"}
	`)
	var chunks []string
	out, err := f.run(t, "pi", request(), agent.Hooks{Text: func(s string) { chunks = append(chunks, s) }})
	if err != nil || out.Text != "onetwo!" || strings.Join(chunks, "/") != "one/tw/!" {
		t.Fatal(out, chunks, err)
	}
}
