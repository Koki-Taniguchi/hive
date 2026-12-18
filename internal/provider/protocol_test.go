package provider

import (
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

// These synthetic edge cases supplement the real, redacted replay fixtures.
func script(s string) *replay { return &replay{in: json.NewDecoder(strings.NewReader(s))} }

func TestCodexBidirectionalRPC(t *testing.T) {
	f := script(`
 {"id":1,"result":{"userAgent":"codex"}}
 {"id":2,"result":{"thread":{"id":"native"}}}
 {"method":"turn/started","params":{"threadId":"native","turn":{"id":"T"}}}
 {"id":0,"method":"item/commandExecution/requestApproval","params":{"command":"ls","cwd":"/x","threadId":"native","turnId":"T"}}
 {"id":"no","method":"item/fileChange/requestApproval","params":{"threadId":"native","turnId":"T"}}
 {"id":"unknown","method":"unrecognized","params":{}}
 {"id":3,"result":{"turn":{"id":"T"}}}
 {"method":"item/agentMessage/delta","params":{"threadId":"other","turnId":"T","itemId":"a","delta":"leak"}}
 {"method":"item/agentMessage/delta","params":{"threadId":"native","turnId":"earlier","itemId":"a","delta":"stale"}}
 {"method":"item/agentMessage/delta","params":{"threadId":"native","turnId":"T","itemId":"a","delta":"one"}}
 {"method":"item/completed","params":{"threadId":"native","turnId":"T","item":{"type":"agentMessage","id":"a","text":"one"}}}
 {"method":"item/completed","params":{"threadId":"native","turnId":"T","item":{"type":"agentMessage","id":"b","text":"two"}}}
 {"method":"thread/tokenUsage/updated","params":{"threadId":"native","turnId":"T","tokenUsage":{"total":{"totalTokens":14766},"last":{"totalTokens":35},"modelContextWindow":258400}}}
 {"method":"account/rateLimits/updated","params":{"rateLimits":{"limitId":"codex","primary":{"usedPercent":45,"windowDurationMins":10080,"resetsAt":1797985191},"secondary":{"usedPercent":0,"windowDurationMins":300}}}}
 {"method":"turn/completed","params":{"threadId":"native","turn":{"id":"wrong","status":"failed"}}}
 {"method":"turn/completed","params":{"threadId":"native","turn":{"id":"T","status":"completed"}}}
 `)
	r := request()
	r.Model = "model-one"
	r.ResumeID = "native"
	var text string
	var asked []agent.Approval
	out, err := f.run(t, "codex", r, agent.Hooks{Text: func(s string) { text += s }, Confirm: func(a agent.Approval) agent.Decision { asked = append(asked, a); return agent.Decision{Allow: true} }})
	if err != nil || out.Text != "onetwo" || text != out.Text || out.Session != "native" {
		t.Fatal(out, err, text)
	}
	if len(asked) != 1 || asked[0] != (agent.Approval{Run: r.Key, Action: "codex command", Details: "/x\nls"}) {
		t.Fatal(asked)
	}
	if len(f.sent) != 7 || f.sent[2]["method"] != "thread/resume" {
		t.Fatal(f.sent)
	}
	p := f.sent[2]["params"].(object)
	if p["excludeTurns"] != true || p["threadId"] != "native" || p["model"] != r.Model {
		t.Fatal(p)
	}
	first := f.sent[4]
	if first["id"] != float64(0) || first["result"].(object)["decision"] != "accept" || f.sent[5]["id"] != "no" || f.sent[5]["result"].(object)["decision"] != "decline" || f.sent[6]["error"].(object)["code"] != float64(-32601) {
		t.Fatal(f.sent)
	}
	u := out.Usage
	if u.Tokens != nil || *u.SessionTokens != 14766 || *u.Context != 35 || *u.Capacity != 258400 || len(u.Limits) != 2 {
		t.Fatal(u)
	}
	a, b := u.Limits[0], u.Limits[1]
	if a.Name != "codex/weekly" || a.UsedPercent != 45 || a.ResetsAt.Unix() != 1797985191 || b.Name != "codex/5h" || b.UsedPercent != 0 || b.ResetsAt != nil {
		t.Fatal(u.Limits)
	}
}

func TestCodexNoEscalation(t *testing.T) {
	for _, change := range []object{
		{"kind": "writeStdin"}, {"kind": "humanCommand"}, {"threadId": "x"}, {"turnId": "wrong"}, {"command": ""},
		{"networkApprovalContext": object{"host": "invalid"}}, {"availableDecisions": []string{"acceptForSession", "decline"}},
		{"additionalPermissions": object{"network": object{"enabled": true}}}, {"environmentId": "other"}, {"grantRoot": "/tmp"},
		{"cwd": 42}, {"threadId": ""}, {"turnId": ""},
	} {
		p := object{"threadId": "t", "turnId": "u", "kind": "command", "command": "cmd"}
		for k, v := range change {
			p[k] = v
		}
		data, _ := json.Marshal(p)
		c := codexTurn{thread: "t", turn: "u", req: request(), hooks: agent.Hooks{Confirm: func(agent.Approval) agent.Decision {
			t.Fatal("unexpected approval", change)
			return agent.Decision{Allow: true}
		}}}
		result, ok := c.approval(packet{Method: "item/commandExecution/requestApproval", Params: data})
		if !ok || result.(object)["decision"] != "decline" {
			t.Fatal(change, result)
		}
	}
}

func TestCodexInterruptedProtocol(t *testing.T) {
	for _, tt := range []struct{ data, want string }{
		{`{"id":8,"result":{}}`, "response ID"},
		{`{"id":1,"error":{"code":-12,"message":"cookie-leak"}}`, "-12"},
		{`{"id":1,"result":null}`, "malformed"},
		{`{"id":1,"result":{}}{"id":2,"result":{"thread":{"id":"different"}}}`, "different thread"},
		{`{"id":1,"result":{}}{"id":2,"result":{"thread":{"id":"s"}}}{"id":3,"result":{"turn":{}}}`, "identity mismatch"},
	} {
		r := request()
		r.ResumeID = "s"
		f := script(tt.data)
		_, err := f.run(t, "codex", r, agent.Hooks{})
		if err == nil || !strings.Contains(err.Error(), tt.want) || strings.Contains(err.Error(), "cookie-leak") || f.calls != 1 {
			t.Fatal(err, f.calls)
		}
	}
}

func TestClaudePermissionAndUsage(t *testing.T) {
	f := script(`
 {"type":"control_response","response":{"request_id":"init","subtype":"success"}}
 {"type":"user","message":{"content":"tool result"}}
 {"type":"control_request","request_id":"r1","request":{"subtype":"can_use_tool","tool_name":"Read","input":{"path":"a"}}}
 {"type":"control_request","request_id":"r2","request":{"subtype":"can_use_tool","tool_name":"Write","input":{"path":"b"}}}
 {"type":"rate_limit_event","rate_limit_info":{"unifiedWindows":{"five_hour":{"utilization":0.37,"resetsAt":1780000000},"week":{"utilization":0.6}}}}
 {"type":"assistant","message":{"content":[{"type":"thinking","thinking":"hidden"},{"type":"text","text":"OK"}]}}
 {"type":"result","session_id":"session","is_error":false,"subtype":"success","result":"OK","usage":{"input_tokens":1,"output_tokens":2,"cache_read_input_tokens":3,"cache_creation_input_tokens":4}}
 `)
	r := request()
	r.Context = "notes"
	r.Model = "m"
	r.ResumeID = "session"
	out, err := f.run(t, "claude", r, agent.Hooks{Confirm: func(a agent.Approval) agent.Decision {
		return agent.Decision{Allow: a.Action == "claude Read" && a.Run == r.Key && a.Details == `{"path":"a"}`}
	}})
	if err != nil || out.Text != "OK" || *out.Usage.Tokens != 10 || out.Session != "session" {
		t.Fatal(out, err)
	}
	if len(out.Usage.Limits) != 2 || out.Usage.Limits[0].UsedPercent != 37 || out.Usage.Limits[0].ResetsAt.Unix() != 1780000000 || out.Usage.Limits[1].UsedPercent != 60 {
		t.Fatal(out.Usage.Limits)
	}
	if f.sent[1]["message"].(object)["content"] != r.Text() {
		t.Fatal(f.sent)
	}
	for j, want := range []string{"allow", "deny"} {
		v := f.sent[2+j]["response"].(object)
		b := v["response"].(object)
		if b["behavior"] != want || v["request_id"] != []string{"r1", "r2"}[j] || v["subtype"] != "success" {
			t.Fatal(v)
		}
		if j == 0 && b["updatedInput"].(object)["path"] != "a" {
			t.Fatal(b)
		}
	}
	for _, arg := range []string{"--permission-prompt-tool", "stdio", "--permission-mode", "default", "--resume", "session", "--model", "m"} {
		if !slices.Contains(f.launch.Args, arg) {
			t.Fatal(f.launch)
		}
	}
}

func TestACPUsageResumeAndPermission(t *testing.T) {
	f := script(`
 {"id":1,"result":{"protocolVersion":1,"agentCapabilities":{"sessionCapabilities":{"resume":{}}}}}
 {"id":2,"result":{}}
 {"id":3,"result":{}}
 {"id":0,"method":"session/request_permission","params":{"sessionId":"s","toolCall":{"title":"safe","rawInput":{"file":"a"}},"options":[{"kind":"allow_always","optionId":"bad"},{"kind":"allow_once","optionId":"A"},{"kind":"reject_once","optionId":"R"}]}}
 {"id":"2","method":"session/request_permission","params":{"sessionId":"s","toolCall":{"title":"reject"},"options":[{"kind":"allow_always","optionId":"bad"},{"kind":"reject_once","optionId":"R"}]}}
 {"method":"session/update","params":{"sessionId":"other","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"bad"}}}}
 {"method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"answer"}}}}
 {"method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"usage_update","used":9716,"size":1048576}}}
 {"id":4,"result":{"stopReason":"end_turn","usage":{"totalTokens":123}}}
 `)
	r := request()
	r.ResumeID = "s"
	r.Model = "m"
	out, err := f.run(t, "antigravity", r, agent.Hooks{Confirm: func(a agent.Approval) agent.Decision { return agent.Decision{Allow: a.Action == "agy safe"} }})
	if err != nil || out.Text != "answer" || out.Session != "s" || *out.Usage.Tokens != 123 || *out.Usage.Context != 9716 || *out.Usage.Capacity != 1048576 {
		t.Fatal(out, err)
	}
	if f.sent[1]["method"] != "session/resume" || f.sent[2]["method"] != "session/set_model" || f.sent[3]["method"] != "session/prompt" {
		t.Fatal(f.sent)
	}
	for i, option := range []string{"A", "R"} {
		m := f.sent[i+4]
		v := m["result"].(object)["outcome"].(object)
		if v["outcome"] != "selected" || v["optionId"] != option || m["jsonrpc"] != "2.0" {
			t.Fatal(m)
		}
	}
}

func TestPiAuthoritativeEnd(t *testing.T) {
	f := script(`
 {"type":"response","id":"state","success":true,"data":{"sessionFile":"/session","model":{"contextWindow":65536}}}
 {"type":"extension_ui_request","id":"7","method":"confirm"}
 {"type":"message_start","message":{"role":"assistant"}}
 {"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"O"}}
 {"type":"message_end","message":{"role":"assistant","content":[{"type":"thinking","thinking":"secret"},{"type":"text","text":"OK"}],"usage":{"totalTokens":4}}}
 {"type":"agent_settled","aborted":false}
 {"type":"response","id":"turn","success":true}
 `)
	r := request()
	r.ResumeID = "/session"
	r.Model = "model"
	out, err := f.run(t, "pi", r, agent.Hooks{})
	if err != nil || out.Text != "OK" || out.Session != "/session" || *out.Usage.Tokens != 4 || *out.Usage.Capacity != 65536 || out.Usage.Context != nil {
		t.Fatal(out, err)
	}
	if !slices.Contains(f.launch.Args, "--session") || !slices.Contains(f.launch.Args, "--model") || f.sent[2]["cancelled"] != true || f.sent[2]["id"] != "7" {
		t.Fatal(f.launch, f.sent)
	}
}

func TestRegistryAndTransportBounds(t *testing.T) {
	f := script("")
	for _, p := range []string{"agy", "claude", "pi", "codex"} {
		_, err := f.run(t, p, request(), agent.Hooks{})
		if !errors.Is(err, io.EOF) {
			t.Fatal(p, err)
		}
	}
	if f.calls != 4 {
		t.Fatal(f.calls)
	}
	r := request()
	r.ResumeID = "--unsafe"
	if _, err := f.run(t, "claude", r, agent.Hooks{}); err == nil || f.calls != 4 {
		t.Fatal(err)
	}
	reg := New(f, []string{"HOME=/x", "PATH=/p"})
	conn, err := reg.Resolve("", "Default")
	if err != nil || conn.Target.Provider != "codex" || conn.Target.Model != "" || conn.Resumable {
		t.Fatal(conn, err)
	}
	if _, err := reg.Resolve("invalid", ""); err == nil {
		t.Fatal("unrecognized provider")
	}
	prof := func(home string) policy.Target {
		c, _ := New(f, []string{"PRIVATE=secret", "PATH=/p", "HOME=" + home}).Resolve("codex", "")
		return c.Target
	}
	if prof("/x") != conn.Target || prof("/y") == conn.Target {
		t.Fatal("profile isolation")
	}
	result := &answer{}
	if err := appendText(result, agent.Hooks{}, strings.Repeat("x", maxReply)); err != nil {
		t.Fatal(err)
	}
	if err := appendText(result, agent.Hooks{}, "y"); err == nil || result.body.Len() != maxReply {
		t.Fatal(err)
	}
}

func TestThinkingStreamIsTransientAcrossAllCLIs(t *testing.T) {
	cases := map[string]string{
		"claude": `
{"type":"control_response","response":{"request_id":"init","subtype":"success"}}
{"type":"assistant","message":{"content":[{"type":"thinking","thinking":"Checking news"},{"type":"text","text":"OK"}]}}
{"type":"result","subtype":"success","result":"OK"}
`,
		"codex": `
{"id":1,"result":{}}
{"id":2,"result":{"thread":{"id":"n"}}}
{"id":3,"result":{"turn":{"id":"T"}}}
{"method":"turn/started","params":{"threadId":"n","turn":{"id":"T"}}}
{"method":"item/reasoning/summaryTextDelta","params":{"threadId":"n","turnId":"T","itemId":"r","delta":"Checking "}}
{"method":"item/reasoning/textDelta","params":{"threadId":"n","turnId":"T","itemId":"r","delta":"news"}}
{"method":"item/agentMessage/delta","params":{"threadId":"n","turnId":"T","itemId":"m","delta":"OK"}}
{"method":"turn/completed","params":{"threadId":"n","turn":{"id":"T","status":"completed"}}}
`,
		"agy": `
{"id":1,"result":{"protocolVersion":1}}
{"id":2,"result":{"sessionId":"s"}}
{"method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"Checking news"}}}}
{"method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"OK"}}}}
{"id":3,"result":{"stopReason":"end_turn"}}
`,
		"pi": `
{"type":"response","id":"state","success":true,"data":{"sessionId":"s","messageCount":0,"pendingMessageCount":0,"isStreaming":false}}
{"type":"message_start","message":{"role":"assistant"}}
{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","delta":"Checking news"}}
{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"OK"}}
{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"OK"}],"usage":{"totalTokens":1}}}
{"type":"agent_settled","aborted":false}
{"type":"response","id":"turn","success":true}
`,
	}
	for name, stream := range cases {
		var thought strings.Builder
		out, err := script(stream).run(t, name, request(), agent.Hooks{Thinking: func(s string) { thought.WriteString(s) }})
		if err != nil || out.Text != "OK" || thought.String() != "Checking news" {
			t.Fatalf("%s: err=%v text=%q thought=%q", name, err, out.Text, thought.String())
		}
	}
	badAgy := `
{"id":1,"result":{"protocolVersion":1}}
{"id":2,"result":{"sessionId":"s"}}
{"method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"agent_thought_chunk","content":"bad"}}}
{"id":3,"result":{"stopReason":"end_turn"}}
`
	if _, err := script(badAgy).run(t, "agy", request(), agent.Hooks{}); err == nil {
		t.Fatal("expected decode error for malformed agent_thought_chunk")
	}
}
