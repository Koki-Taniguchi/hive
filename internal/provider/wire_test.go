package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

func checkWire(t *testing.T, got []object, want string) {
	t.Helper()
	d := json.NewDecoder(strings.NewReader(want))
	for i := 0; ; i++ {
		var v object
		err := d.Decode(&v)
		if errors.Is(err, io.EOF) {
			if i != len(got) {
				t.Errorf("extra packets %#v", got[i:])
			}
			return
		}
		if err != nil || i >= len(got) {
			t.Fatalf("packet %d: %v", i, err)
		}
		if !reflect.DeepEqual(got[i], v) {
			t.Errorf("packet %d: got %#v want %#v", i, got[i], v)
		}
	}
}
func TestOutboundRequests(t *testing.T) {
	r := request()
	for _, tt := range []struct {
		name, input, want string
		args              []string
	}{
		{"codex", `{"id":1,"result":{}}{"id":2,"result":{"thread":{"id":"t"}}}`, `
   {"id":1,"method":"initialize","params":{"clientInfo":{"name":"hive","version":"0.1.0"},"capabilities":{"experimentalApi":false}}}
   {"method":"initialized","params":{}}
   {"id":2,"method":"thread/start","params":{"cwd":"/workspace","approvalPolicy":"on-request","sandbox":"read-only"}}
   {"id":3,"method":"turn/start","params":{"threadId":"t","input":[{"type":"text","text":"offline probe"}],"summary":"auto"}}
  `, []string{"app-server", "--stdio", "-c", "features.plugins=false", "-c", "features.apps=false", "-c", "features.skill_mcp_dependency_install=false", "-c", "skills.include_instructions=false", "-c", "skills.bundled.enabled=false"}},
		{"agy", `{"id":1,"result":{"protocolVersion":1}}{"id":2,"result":{"sessionId":"s"}}`, `
   {"id":1,"jsonrpc":"2.0","method":"initialize","params":{"protocolVersion":1,"clientCapabilities":{},"clientInfo":{"name":"hive","version":"0.1.0"}}}
   {"id":2,"jsonrpc":"2.0","method":"session/new","params":{"cwd":"/workspace","mcpServers":[]}}
   {"id":3,"jsonrpc":"2.0","method":"session/prompt","params":{"sessionId":"s","prompt":[{"type":"text","text":"offline probe"}]}}
  `, []string{"acp"}},
		{"claude", `{"type":"control_response","response":{"request_id":"init","subtype":"success"}}`, `
   {"type":"control_request","request_id":"init","request":{"subtype":"initialize","hooks":null}}
   {"type":"user","message":{"role":"user","content":"offline probe"}}
  `, []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--include-partial-messages", "--verbose", "--permission-prompt-tool", "stdio", "--permission-mode", "default", "--thinking-display", "summarized", "--strict-mcp-config", "--disable-slash-commands"}},
		{"pi", `{"type":"response","id":"state","success":true}`, `
   {"id":"state","type":"get_state"}
   {"type":"prompt","id":"turn","message":"offline probe"}
  `, []string{"--mode", "rpc", "--no-tools", "--no-extensions", "--no-mcp", "--no-approve", "--no-skills", "--no-prompt-templates"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := script(tt.input)
			if _, err := f.run(t, tt.name, r, agent.Hooks{}); !errors.Is(err, io.EOF) {
				t.Fatal(err)
			}
			if !slices.Equal(f.launch.Args, tt.args) {
				t.Fatal(f.launch)
			}
			checkWire(t, f.sent, tt.want)
		})
	}
}

func TestFailClosedRequests(t *testing.T) {
	f := script(`{"id":1,"result":{}}{"id":2,"result":{"thread":{"id":"x"}}}{"id":3,"result":{"turn":{"id":"t"}}}
 {"id":"perm","method":"item/permissions/requestApproval","params":{}}
 {"id":1,"method":"mcpServer/elicitation/request","params":{}}
 {"id":"ask","method":"item/tool/requestUserInput","params":{}}
 {"id":"exec","method":"item/commandExecution/requestApproval","params":{"command":"ls","threadId":"x","turnId":"t"}}
 {"method":"turn/completed","params":{"threadId":"x","turn":{"id":"t","status":"completed"}}}`)
	if _, err := f.run(t, "codex", request(), agent.Hooks{}); err != nil {
		t.Fatal(err)
	}
	checkWire(t, f.sent[4:], `
  {"id":"perm","result":{"permissions":{},"scope":"turn"}}
  {"id":1,"result":{"action":"decline","content":null}}
  {"id":"ask","result":{"answers":{}}}
  {"id":"exec","result":{"decision":"decline"}}
 `)
	f = script(`
 {"type":"control_request","request_id":"unknown","request":{"subtype":"unknown"}}
 {"type":"control_request","request_id":"no","request":{"subtype":"can_use_tool","tool_name":"run","input":{"cmd":"pwd"}}}
 {"type":"control_response","response":{"request_id":"init","subtype":"success"}}
 {"type":"control_request","request_id":"bad","request":{"subtype":"can_use_tool","tool_name":"run","input":null}}
 {"type":"result","subtype":"success","is_error":false,"result":"done"}
 `)
	deny := agent.Hooks{Confirm: func(a agent.Approval) agent.Decision {
		t.Fatal("unsafe approval", a)
		return agent.Decision{Allow: false}
	}}
	if out, err := f.run(t, "claude", request(), deny); err != nil || out.Text != "done" {
		t.Fatal(out, err)
	}
	checkWire(t, f.sent[1:], `
 {"type":"control_response","response":{"request_id":"unknown","subtype":"error","error":"unsupported client request"}}
 {"type":"control_response","response":{"request_id":"no","subtype":"success","response":{"behavior":"deny","message":"not approved by user"}}}
 {"type":"user","message":{"role":"user","content":"offline probe"}}
 {"type":"control_response","response":{"request_id":"bad","subtype":"success","response":{"behavior":"deny","message":"not approved by user"}}}
 `)
	f = script(`
 {"id":1,"result":{"protocolVersion":1}}
 {"id":2,"result":{"sessionId":"s"}}
 {"id":0,"method":"session/request_permission","params":{"sessionId":"s","toolCall":{"title":"run"},"options":[{"kind":"allow_always","optionId":"bad"}]}}
 {"id":1,"method":"session/request_permission","params":{"sessionId":"stale","toolCall":{"title":"run"},"options":[{"kind":"allow_once","optionId":"bad"}]}}
 {"method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"tool_call_update","content":[]}}}
 {"id":3,"result":{"stopReason":"end_turn"}}
 `)
	if _, err := f.run(t, "agy", request(), deny); err != nil {
		t.Fatal(err)
	}
	checkWire(t, f.sent[3:], `
 {"id":0,"jsonrpc":"2.0","result":{"outcome":{"outcome":"cancelled"}}}
 {"id":1,"jsonrpc":"2.0","result":{"outcome":{"outcome":"cancelled"}}}
 `)
}

type failSend struct {
	*replay
	fail     int
	attempts int
}

var injected = errors.New("injected send error")

func (w *failSend) Send(v any) error {
	w.attempts++
	if w.attempts == w.fail+1 {
		return injected
	}
	return w.replay.Send(v)
}
func TestWriteFailuresNeverSubmitAgain(t *testing.T) {
	for _, tt := range []struct {
		name, input string
		n           int
	}{
		{"codex", `{"id":1,"result":{}}` + codexConfig + `{"id":3,"result":{"thread":{"id":"t"}}}{"id":4,"result":{}}`, 6},
		{"agy", `{"id":1,"result":{"protocolVersion":1}}{"id":2,"result":{"sessionId":"s"}}{"id":3,"result":{}}`, 4},
		{"pi", `{"type":"response","id":"state","success":true}{"type":"extension_ui_request","method":"select","id":"x"}`, 3},
		{"claude", `{"type":"control_response","response":{"request_id":"init","subtype":"success"}}{"type":"control_request","request_id":"a"}`, 3},
	} {
		for n := range tt.n {
			f := &failSend{replay: script(tt.input), fail: n}
			r := request()
			r.Context = "history"
			r.Model = "test"
			a := New(nil, nil).adapters[tt.name]
			if err := a.run(f, r, agent.Hooks{}, &answer{}); !errors.Is(err, injected) || len(f.sent) != n || f.attempts != n+1 {
				t.Fatalf("%s write %d: %v", tt.name, n, err)
			}
		}
	}
}

func TestMalformedOrFailedTurns(t *testing.T) {
	const claude = `{"type":"control_response","response":{"request_id":"init","subtype":"success"}}`
	const agy = `{"id":1,"result":{"protocolVersion":1}}`
	const pi = `{"type":"response","id":"state","success":true,"data":{"sessionFile":"/tmp/pi"}}`
	for i, tt := range []struct{ name, resume, input, reason string }{
		{"agy", "", `{"id":1,"result":{"protocolVersion":2}}`, "unsupported"},
		{"agy", "s", agy, "cannot resume"},
		{"agy", "", agy + `{"id":2,"result":{}}`, "did not return"},
		{"agy", "", agy + `{"id":2,"result":{"sessionId":"s"}}{"id":3,"result":{"stopReason":"cancelled"}}`, "before end_turn"},
		{"claude", "", `{"type":"control_response","response":{"request_id":"init","subtype":"error"}}`, "initialization"},
		{"claude", "", `{"type":"control_request","request":{}}`, "ID missing"},
		{"claude", "prev", `{"type":"system","session_id":"other"}`, "changed session"},
		{"claude", "", `{"type":"system","session_id":"x"}{"type":"system","session_id":"y"}`, "changed session"},
		{"claude", "", `{"type":"result","subtype":"success"}`, "before submission"},
		{"claude", "", claude + `{"type":"result","subtype":"success","is_error":true}`, "turn failed"},
		{"claude", "", claude + `{"type":"result","subtype":"error"}`, "turn failed"},
		{"pi", "", `{"type":"response","id":"state","success":false}`, "get_state failed"},
		{"pi", "/different", pi, "session mismatch"},
		{"pi", "", pi + `{"type":"response","id":"turn","success":true,"data":{"disposition":"handled"}}`, "instead of starting"},
		{"pi", "", pi + `{"type":"agent_settled","aborted":true}`, "aborted"},
		{"pi", "", pi + `{"type":"message_end","message":{"role":"assistant","stopReason":"error"}}{"type":"agent_settled"}`, "failed"},
		{"pi", "", pi + `{"type":"message_end","message":{"role":"assistant","content":{}}}`, "malformed"},
	} {
		t.Run(fmt.Sprintf("%s-%d", tt.name, i), func(t *testing.T) {
			f := script(tt.input)
			r := request()
			r.ResumeID = tt.resume
			if _, err := f.run(t, tt.name, r, agent.Hooks{}); err == nil || !strings.Contains(err.Error(), tt.reason) {
				t.Fatal(err)
			}
		})
	}
}
