package provider

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

func neverApprove(t *testing.T) agent.Hooks {
	return agent.Hooks{
		Confirm: func(a agent.Approval) agent.Decision {
			t.Fatal("unexpected approval", a)
			return agent.Decision{Allow: true}
		},
		Input: func(q agent.Question) []string { t.Fatal("unexpected question", q); return []string{"yes"} },
	}
}
func TestAgyNeverConfusesGrantAndRefusal(t *testing.T) {
	const setup = `{"id":1,"result":{"protocolVersion":1}}{"id":2,"result":{"sessionId":"s"}}`
	const body = `{"id":0,"method":"session/request_permission","params":{"sessionId":"s","toolCall":{"title":"run","rawInput":{"cmd":"a"}},"options":[{"kind":"allow_once","optionId":"yes"},{"kind":"reject_once","optionId":"no"}]}}`
	const end = `{"id":3,"result":{"stopReason":"end_turn"}}`
	for _, rewrite := range [][2]string{
		{`"no"`, `"yes"`}, {`"yes"`, `" "`}, {`"no"`, `""`}, {`"reject_once"`, `"allow_once"`}, {`"allow_once"`, `"reject_once"`},
		{`"options":[`, `"options":[{"kind":"allow_always","optionId":"no"},`},
		{`"options":[`, `"options":[{"kind":"allow_always","optionId":"yes"},`},
		{`"options":[`, `"options":[{"kind":"reject_once","optionId":"other"},`},
	} {
		f := script(setup + strings.Replace(body, rewrite[0], rewrite[1], 1) + end)
		if _, e := f.run(t, "agy", request(), neverApprove(t)); e != nil {
			t.Fatal(e)
		}
		checkWire(t, f.sent[3:], `{"jsonrpc":"2.0","id":0,"result":{"outcome":{"outcome":"cancelled"}}}`)
	}
	for _, rewrite := range [][2]string{{`"rawInput"`, `"missing"`}, {`{"cmd":"a"}`, "null"}, {`"run"`, `"  "`}} {
		f := script(setup + strings.Replace(body, rewrite[0], rewrite[1], 1) + end + `{"id":4,"result":{"stopReason":"end_turn"}}`)
		if _, e := f.run(t, "agy", request(), neverApprove(t)); e != nil {
			t.Fatal(e)
		}
		checkWire(t, f.sent[3:], `{"jsonrpc":"2.0","id":0,"result":{"outcome":{"outcome":"selected","optionId":"no"}}}{"jsonrpc":"2.0","id":4,"method":"session/prompt","params":{"sessionId":"s","prompt":[{"type":"text","text":"`+agyGoOn+`"}]}}`)
	}
}

func TestLateAndPrematureApprovals(t *testing.T) {
	f := script(fmt.Sprintf(`{"type":"control_request","request_id":"ask","request":{"subtype":"can_use_tool","tool_name":"AskUserQuestion","input":{"questions":%s}}}
 {"type":"control_response","response":{"request_id":"init","subtype":"success"}}
 {"type":"result","subtype":"success"}`, claudeQuestions))
	if _, e := f.run(t, "claude", request(), neverApprove(t)); e != nil {
		t.Fatal(e)
	}
	checkWire(t, f.sent[1:2], `{"type":"control_response","response":{"request_id":"ask","subtype":"success","response":{"behavior":"deny","message":"not approved by user"}}}`)
	s := codexTurn{thread: "t", turn: "u", hooks: neverApprove(t)}
	for _, cmd := range []string{"", "  \t ", "\n"} {
		raw, _ := json.Marshal(object{"threadId": "t", "turnId": "u", "command": cmd})
		res, ok := s.approval(packet{Method: "item/commandExecution/requestApproval", Params: raw})
		if !ok || res.(object)["decision"] != "decline" {
			t.Fatal(res)
		}
	}
	s.status = "completed"
	if e := s.notice(packet{Method: "item/agentMessage/delta", Params: json.RawMessage(`{"threadId":"t","turnId":"u","itemId":"x","delta":"late"}`)}); e != nil {
		t.Fatal(e)
	}
}

func TestQuestionBatchBoundaries(t *testing.T) {
	good := []promptQuestion{{ID: "a", Question: "A"}, {ID: "b", Question: "B"}, {ID: "c", Question: "C"}, {ID: "d", Question: "D"}}
	for _, items := range [][]promptQuestion{{}, append(good, promptQuestion{ID: "e", Question: "E"}), {{ID: "  ", Question: "one?"}}, {{ID: "x", Question: "one?", IsSecret: true}}} {
		if v := (questionBatch{Questions: items}).collect(neverApprove(t), "run", true); v != nil {
			t.Fatal(v)
		}
	}
	h := agent.Hooks{Input: func(q agent.Question) []string { return []string{"answer"} }}
	if v := (questionBatch{Questions: good}).collect(h, "run", true); len(v) != 4 {
		t.Fatal(v)
	}
}

func TestClaudeNewAssistantMessageSupersedesEarlierError(t *testing.T) {
	const begin = `{"type":"control_response","response":{"request_id":"init","subtype":"success"}}
 {"type":"system","subtype":"status"}
 {"type":"assistant","error":"rate_limit","message":{"content":[]}}
 {"type":"assistant","message":{"content":[{"type":"text","text":"ok","name":"Bash","id":"never"}]}}
 {"type":"result","subtype":"error","is_error":true}`
	r := request()
	r.Plan = true
	got, e := script(begin).run(t, "claude", r, agent.Hooks{})
	if e == nil || got.Usage.Limit != nil || got.Text != "ok" || len(got.Activity.Items) != 0 {
		t.Fatal(got, e)
	}
}

func TestClaudeDefaultDenialMessage(t *testing.T) {
	f := script(`{"type":"control_response","response":{"request_id":"init","subtype":"success"}}
 {"type":"control_request","request_id":"deny","request":{"subtype":"can_use_tool","tool_name":"Edit","input":{}}}
 {"type":"result","subtype":"success"}`)
	if _, err := f.run(t, "claude", request(), agent.Hooks{}); err != nil {
		t.Fatal(err)
	}
	checkWire(t, f.sent[2:], `{"type":"control_response","response":{"request_id":"deny","subtype":"success","response":{"behavior":"deny","message":"not approved by user"}}}`)
}
