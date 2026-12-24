package provider

import (
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

func TestPiSettledSealsTheTurnUntilPromptAcknowledgement(t *testing.T) {
	const before = `{"type":"response","id":"state","command":"get_state","success":true}
{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"answer"}],"usage":{"totalTokens":5}}}
{"type":"agent_settled"}`
	const ack = `{"type":"response","command":"prompt","id":"turn","success":true}`
	for name, late := range map[string]string{
		"delta":   `{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"unrelated"}}`,
		"message": `{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"late"}],"usage":{"totalTokens":100}}}`,
		"settled": `{"type":"agent_settled","aborted":true}`,
		"tool":    `{"type":"tool_execution_start","toolCallId":"late","toolName":"bash","args":{"command":"test"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			var stream strings.Builder
			h := agent.Hooks{Text: func(s string) { stream.WriteString(s) }, Steering: func(agent.SteerFunc) { t.Fatal("late steering") }}
			out, err := script(before+late+ack).run(t, "pi", request(), h)
			if err != nil || out.Text != "answer" || stream.String() != "answer" || out.Usage.Tokens == nil || *out.Usage.Tokens != 5 || out.Activity.Summary() != nil {
				t.Fatal(out, stream.String(), err)
			}
		})
	}
	ui := script(before + `{"type":"extension_ui_request","id":"late","method":"confirm"}` + ack)
	if out, e := ui.run(t, "pi", request(), agent.Hooks{}); e != nil || out.Text != "answer" || len(ui.sent) != 3 || ui.sent[2]["cancelled"] != true {
		t.Fatal(out, e, ui.sent)
	}
	if _, err := script(before+`{"type":"response","command":"prompt","id":"turn","success":false}`).run(t, "pi", request(), agent.Hooks{}); err == nil {
		t.Fatal("turn accepted without a successful acknowledgement")
	}
}

func TestPiResponseNamesMustMatchWhenPresent(t *testing.T) {
	const end = `{"type":"agent_settled"}`
	const start = `{"type":"response","command":"get_state","id":"state","success":true}`
	const ack = `{"type":"response","command":"prompt","id":"turn","success":true}`
	for _, tc := range []struct {
		stream string
		sent   int
	}{
		{strings.Replace(start, "get_state", "steer", 1) + ack + end, 1},
		{start + strings.Replace(ack, "prompt", "get_state", 1) + end, 2},
	} {
		f := script(tc.stream)
		if _, err := f.run(t, "pi", request(), agent.Hooks{}); err == nil || len(f.sent) != tc.sent {
			t.Fatal(tc, err, f.sent)
		}
	}
}

// A notification and a dialog carry plain text in the field that holds an
// object in the message events.
func TestPiUIRequestsCarryPlainText(t *testing.T) {
	const notify = `{"type":"extension_ui_request","id":"n","method":"notify","message":"MCP server down","notifyType":"error"}`
	const confirm = `{"type":"extension_ui_request","id":"c","method":"confirm","title":"Allow?","message":"Run it"}`
	const start = `{"type":"response","id":"state","command":"get_state","success":true}{"type":"response","id":"turn","command":"prompt","success":true}`
	const end = `{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"answer"}],"usage":{"totalTokens":5}}}`
	const settled = `{"type":"agent_settled"}`
	f := script(notify + start + notify + confirm + end + settled)
	out, err := f.run(t, "pi", request(), agent.Hooks{})
	if err != nil || out.Text != "answer" || *out.Usage.Tokens != 5 {
		t.Fatal(out, err)
	}
	checkWire(t, f.sent[2:], `{"type":"extension_ui_response","id":"c","cancelled":true}`)
	for _, event := range []string{"message_start", "message_end"} {
		if _, err := script(start+`{"type":"`+event+`","message":"text"}`+settled).run(t, "pi", request(), agent.Hooks{}); err == nil || !strings.Contains(err.Error(), "malformed") {
			t.Fatal(event, err)
		}
	}
}
