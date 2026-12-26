package provider

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

func TestExplicitRefusalIsBinding(t *testing.T) {
	var asked []agent.Approval
	h := agent.Hooks{Confirm: func(a agent.Approval) agent.Decision {
		asked = append(asked, a)
		return agent.Decision{Allow: false}
	}}
	f := script(`
 {"id":1,"result":{"protocolVersion":1}}
 {"id":2,"result":{"sessionId":"s"}}
 {"id":"early","method":"session/request_permission","params":{"sessionId":"s","toolCall":{"title":"early"},"options":[{"kind":"allow_once","optionId":"bad"}]}}
 {"id":3,"result":{}}
 {"id":"once","method":"session/request_permission","params":{"sessionId":"s","toolCall":{"title":"change","rawInput":{"path":"x"}},"options":[{"kind":"allow_once","optionId":"Y"},{"kind":"reject_once","optionId":"N"}]}}
 {"id":"invalid","method":"session/request_permission","params":{"sessionId":"s","toolCall":{},"options":[{"kind":"allow_once","optionId":"Y"}]}}
 {"id":"broken","method":"session/request_permission","params":{"sessionId":"s","toolCall":{"title":"broken"},"options":[{"kind":"allow_once","optionId":"Y"},42]}}
 {"id":4,"result":{"stopReason":"end_turn"}}
 {"id":5,"result":{"stopReason":"end_turn"}}
 `)
	r := request()
	r.Model = "test"
	if _, err := f.run(t, "agy", r, h); err != nil {
		t.Fatal(err)
	}
	if len(f.sent) != 9 {
		t.Fatal(f.sent)
	}
	checkWire(t, f.sent[3:4], `{"jsonrpc":"2.0","id":"early","result":{"outcome":{"outcome":"cancelled"}}}`)
	checkWire(t, f.sent[5:], `
 {"jsonrpc":"2.0","id":"once","result":{"outcome":{"outcome":"selected","optionId":"N"}}}
 {"jsonrpc":"2.0","id":"invalid","result":{"outcome":{"outcome":"cancelled"}}}
 {"jsonrpc":"2.0","id":"broken","result":{"outcome":{"outcome":"cancelled"}}}
 {"jsonrpc":"2.0","id":5,"method":"session/prompt","params":{"sessionId":"s","prompt":[{"type":"text","text":"`+agyGoOn+`"}]}}
 `)
	if len(asked) != 1 || asked[0].Action != "agy change" || asked[0].Details != `{"path":"x"}` {
		t.Fatal(asked)
	}
	f = script(`
 {"type":"control_response","response":{"request_id":"different","subtype":"error"}}
 {"type":"control_response","response":{"request_id":"init","subtype":"success"}}
 {"type":"control_request","request_id":"bad","request":{"subtype":"can_use_tool","input":{}}}
 {"type":"control_request","request_id":"real","request":{"subtype":"can_use_tool","tool_name":"Edit","input":{"file":"x"}}}
 {"type":"rate_limit_event","rate_limit_info":{"rateLimitType":"week","utilization":0.5,"resetsAt":0}}
 {"type":"result","subtype":"success"}
 `)
	out, err := f.run(t, "claude", r, h)
	if err != nil || len(asked) != 2 || asked[1].Action != "claude Edit" || len(out.Usage.Limits) != 1 || out.Usage.Limits[0].UsedPercent != 50 || out.Usage.Limits[0].ResetsAt.Unix() != 0 {
		t.Fatal(asked, out, err)
	}
	for _, msg := range f.sent[2:] {
		resp := msg["response"].(object)["response"].(object)
		if resp["behavior"] != "deny" || resp["updatedInput"] != nil {
			t.Fatal(resp)
		}
	}
	s := codexTurn{req: r, thread: "thread", turn: "turn", hooks: h}
	params := json.RawMessage(`{"threadId":"thread","turnId":"turn","command":"pwd","cwd":"/dir","kind":"command","networkApprovalContext":null,"availableDecisions":["accept","decline"]}`)
	for _, method := range []string{"item/commandExecution/requestApproval", "item/fileChange/requestApproval"} {
		res, ok := s.approval(packet{Method: method, Params: params})
		if !ok || res.(object)["decision"] != "decline" {
			t.Fatal(method, res)
		}
	}
	if len(asked) != 3 || asked[2].Action != "codex command" || asked[2].Details != "/dir\npwd" {
		t.Fatal(asked)
	}
	s.hooks.Confirm = func(agent.Approval) agent.Decision { return agent.Decision{Allow: true} }
	res, ok := s.approval(packet{Method: "item/commandExecution/requestApproval", Params: params})
	if !ok || res.(object)["decision"] != "accept" {
		t.Fatal(res)
	}
}

func TestPiDeclinesExtensionUI(t *testing.T) {
	for _, method := range []string{"input", "editor", "confirm", "select"} {
		f := script(`{"type":"response","id":"state","success":true,"data":{"sessionFile":"relative","model":{"contextWindow":1}}}
   {"type":"extension_ui_request","method":"` + method + `","id":"q"}
   {"type":"agent_settled"}
   {"type":"response","id":"turn","success":false}`)
		out, err := f.run(t, "pi", request(), agent.Hooks{Confirm: func(agent.Approval) agent.Decision {
			t.Fatal("pi asked for elevated permissions")
			return agent.Decision{Allow: true}
		}})
		if err == nil || !strings.Contains(err.Error(), "rejected") || out.Session != "" || *out.Usage.Capacity != 1 {
			t.Fatal(out, err)
		}
		checkWire(t, f.sent[2:], `{"type":"extension_ui_response","id":"q","cancelled":true}`)
	}
}

// The user stopped the turn, but a request was already on its way.
func TestNothingIsApprovedAfterTheTurnWasStopped(t *testing.T) {
	const codexTurnOpen = `{"id":1,"result":{}}{"id":2,"result":{"thread":{"id":"x"}}}{"id":3,"result":{"turn":{"id":"t"}}}`
	const codexDone = `{"method":"turn/completed","params":{"threadId":"x","turn":{"id":"t","status":"completed"}}}`
	for name, tc := range map[string]struct {
		cli, wire, live, stopped string
		mode                     policy.Permission
	}{
		"agy": {"agy", `{"id":1,"result":{"protocolVersion":1}}{"id":2,"result":{"sessionId":"s"}}{"id":"a","method":"session/request_permission","params":` + acpPermissionRequest + `}{"id":3,"result":{"stopReason":"end_turn"}}`,
			`"optionId":"Y"`, `"outcome":"cancelled"`, policy.Auto},
		"codex command": {"codex", codexTurnOpen + `{"id":"a","method":"item/commandExecution/requestApproval","params":{"threadId":"x","turnId":"t","command":"ls"}}` + codexDone,
			`"decision":"accept"`, `"decision":"decline"`, policy.Bypass},
		"codex tool": {"codex", codexTurnOpen + `{"id":"a","method":"mcpServer/elicitation/request","params":{"threadId":"x","turnId":"t","serverName":"hive","mode":"form","_meta":{"codex_approval_kind":"mcp_tool_call","tool_name":"memory_write","tool_params":{}}}}` + codexDone,
			`"action":"accept"`, `"action":"decline"`, policy.Bypass},
		"claude": {"claude", claudeInit + claudeAsk("mcp__hive__service_call") + claudeResult,
			`"behavior":"allow"`, `"behavior":"deny"`, policy.Default},
	} {
		for _, stopped := range []bool{false, true} {
			f := script(tc.wire)
			reg := New(f, nil)
			reg.Tools = &toolbox{}
			recordedSessions(reg)
			conn, err := reg.Resolve(tc.cli, "")
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			want := tc.live
			if stopped {
				cancel()
				want = tc.stopped
			}
			r := request()
			r.Permission, r.Grant = tc.mode, agent.Grant{Run: r.Key, Secret: "s"}
			_, err = conn.Driver.Run(ctx, r, agent.Hooks{})
			cancel()
			if sent := string(mustJSON(f.sent)); err != nil || !strings.Contains(sent, want) {
				t.Error(name, stopped, err, sent)
			}
		}
	}
}
