package provider

import (
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

func TestFinalAnswerBoundary(t *testing.T) {
	prefix := activityCodexOpen + `
 {"method":"item/completed","params":{"threadId":"native-id","turnId":"T","item":{"id":"a","type":"agentMessage","phase":"commentary","text":"確認中"}}}
 `
	last := `
 {"method":"item/completed","params":{"threadId":"native-id","turnId":"T","item":{"id":"b","type":"agentMessage","phase":"final_answer","text":"済"}}}
 `
	delta := `
 {"method":"item/agentMessage/delta","params":{"threadId":"native-id","turnId":"T","itemId":"b","delta":"済"}}
 `
	claude := `
 {"type":"control_response","response":{"request_id":"init","subtype":"success"}}
 {"type":"assistant","message":{"content":[{"type":"text","text":"確認中"}]}}
 {"type":"assistant","message":{"content":[{"type":"text","text":"済"}]}}
 {"type":"result","subtype":"success","result":"済"}
 `
	pi := `
 {"type":"response","id":"state","success":true,"data":{}}
 {"type":"response","id":"turn","success":true}
 {"type":"message_end","message":{"role":"assistant","stopReason":"toolUse","content":[{"type":"text","text":"確認中"}]}}
 {"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"済"}]}}
 {"type":"agent_settled"}
 `
	for _, tt := range []struct{ name, data, want string }{
		{"claude", claude, "済"}, {"claude", strings.Replace(claude, `"result":"済"`, `"result":"other"`, 1), "確認中済"},
		{"pi", pi, "済"}, {"pi", strings.Replace(pi, `"stop"`, `"limit"`, 1), "確認中済"},
		{"codex", prefix + last + activityCodexEnd, "済"},
		{"codex", prefix + delta + last + activityCodexEnd, "済"},
		{"codex", prefix + strings.Replace(last, "final_answer", "partial_answer", 1) + activityCodexEnd, "確認中済"},
	} {
		out, err := script(tt.data).run(t, tt.name, request(), agent.Hooks{})
		if err != nil || out.Text != "確認中済" || out.FinalText() != tt.want {
			t.Fatal(tt.name, out, err)
		}
	}
}

func TestOnlySuffixTextCanDefineTheFinalAnswer(t *testing.T) {
	var a answer
	const body = "intermediate 最終回答  "
	a.body.WriteString(body)
	for _, invalid := range []string{"  ", "", "intermediate", "other", "最終回答"} {
		a.final(invalid)
		if a.FinalOffset != 0 {
			t.Fatal(invalid, a.FinalOffset)
		}
	}

}

func TestNewTextInvalidatesFinalSuffix(t *testing.T) {
	for _, msg := range []string{"", "more"} {
		var a answer
		a.body.WriteString("intermediate 最終回答  ")
		a.final("最終回答  ")
		if err := appendText(&a, agent.Hooks{}, msg); err != nil {
			t.Fatal(err)
		}
		if msg == "" && a.FinalOffset != len("intermediate ") || msg != "" && a.FinalOffset != 0 {
			t.Fatal(msg, a.FinalOffset)
		}
	}
}

func TestPiToolUseInvalidatesPriorAnswer(t *testing.T) {
	const pi = `{"type":"response","id":"state","success":true}{"type":"response","id":"turn","success":true,"error":"HTTP 429"}
 {"type":"message_end","message":{"role":"assistant","stopReason":"toolUse","content":[{"type":"text","text":"one"}]}}
 {"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"two"}]}}
 {"type":"message_end","message":{"role":"assistant","stopReason":"toolUse","content":[{"type":"text","text":"three"}]}}
 {"type":"agent_settled"}`
	if out, err := script(pi).run(t, "pi", request(), agent.Hooks{}); err != nil || out.FinalOffset != 0 || out.FinalText() != "onetwothree" {
		t.Fatal(out, err)
	}
}
