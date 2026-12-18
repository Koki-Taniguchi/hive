package provider

import (
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"testing"
)

func TestClaudeRefusalForwardsOnlyUserFeedback(t *testing.T) {
	f := script(`
        {"type":"control_response","response":{"request_id":"init","subtype":"success"}}
        {"type":"control_request","request_id":"denied","request":{"subtype":"can_use_tool","tool_name":"Edit","input":{"file":"original"}}}
        {"type":"result","subtype":"success"}}
    `)
	_, err := f.run(t, "claude", request(), agent.Hooks{Confirm: func(a agent.Approval) agent.Decision {
		if !a.Feedback || a.Run != "request" || a.Action != "claude Edit" {
			t.Fatal(a)
		}
		return agent.Decision{Message: "調査だけして"}
	}})
	if err != nil {
		t.Fatal(err)
	}
	checkWire(t, f.sent[2:], `{"type":"control_response","response":{"request_id":"denied","subtype":"success","response":{"behavior":"deny","message":"調査だけして"}}}`)
}
