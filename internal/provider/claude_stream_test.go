package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

const (
	claudeOpen  = `{"type":"control_response","response":{"request_id":"init","subtype":"success"}}`
	claudeStart = `{"type":"stream_event","event":{"type":"message_start","message":{"id":"m","content":[]}},"parent_tool_use_id":null}`
	claudeStop  = `{"type":"stream_event","event":{"type":"content_block_stop","index":0},"parent_tool_use_id":null}`
	claudeRetry = claudeStop + `{"type":"stream_event","event":{"type":"message_stop"},"parent_tool_use_id":null}{"type":"system","subtype":"api_retry","attempt":1,"error_status":null,"error":"unknown"}`
)

func jsonText(v string) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

func claudeDelta(kind, text string) string {
	return fmt.Sprintf(`{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"%s_delta","%[1]s":%s}},"parent_tool_use_id":null}`, kind, jsonText(text))
}

func claudeBlock(kind, text string) string {
	return fmt.Sprintf(`{"type":"assistant","message":{"content":[{"type":"%s","%[1]s":%s}]},"parent_tool_use_id":null}`, kind, jsonText(text))
}

func claudeDone(text string) string {
	return `{"type":"result","subtype":"success","is_error":false,"result":` + jsonText(text) + `}`
}

func TestClaudePartialMessages(t *testing.T) {
	text := func(v string) string { return claudeDelta("text", v) }
	think := func(v string) string { return claudeDelta("thinking", v) }
	said := func(v string) string { return claudeBlock("text", v) }
	thought := func(v string) string { return claudeBlock("thinking", v) }
	child := func(v string) string {
		return strings.Replace(v, `"parent_tool_use_id":null`, `"parent_tool_use_id":"child"`, 1)
	}
	const tool = `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"u","name":"Read","input":{}}]}}`
	const failed = `{"type":"result","subtype":"success","is_error":true,"api_error_status":500,"result":"API Error: 500 busy"}`
	const busy = `{"type":"assistant","error":"server_error","api_error_status":500,"message":{"content":[{"type":"text","text":"API Error: 500 busy"}]}}`
	const limited = `{"type":"assistant","error":"rate_limit","message":{"content":[{"type":"text","text":"private"}]}}`
	const start, stop, retry = claudeStart, claudeStop, claudeRetry
	const messageStop = `{"type":"stream_event","event":{"type":"message_stop"},"parent_tool_use_id":null}`
	for _, tt := range []struct {
		name, wire       string
		live, body, last string
		thoughts         string
		fails            bool
	}{
		{name: "no partial events", wire: thought("why") + said("one") + tool + said("two") + claudeDone("two"),
			live: "one|two", body: "onetwo", last: "two", thoughts: "why\n"},
		{name: "equal", wire: start + text("Hel") + text("lo") + said("Hello") + stop + claudeDone("Hello"),
			live: "Hel|lo", body: "Hello", last: "Hello"},
		{name: "final after commentary", wire: start + text("確認") + text("中") + said("確認中") + stop + tool + start + text("済") + said("済") + stop + claudeDone("済"),
			live: "確認|中|済", body: "確認中済", last: "済"},
		{name: "remainder", wire: start + text("Hel") + said("Hello") + claudeDone("Hello"),
			live: "Hel|lo", body: "Hello", last: "Hello"},
		{name: "different complete text", wire: start + text("Hel") + said("Bye") + claudeDone("Bye"),
			live: "Hel|\n\nBye", body: "Bye", last: "Bye"},
		{name: "blocks confirmed together", wire: start + text("one") + stop + text("two") + said("one") + said("") + said("two") + claudeDone("onetwo"),
			live: "one|two", body: "onetwo", last: "onetwo"},
		{name: "identical retry", wire: start + text("Hel") + text("lo") + retry + start + text("Hel") + text("lo") + said("Hello") + claudeDone("Hello"),
			live: "Hel|lo", body: "Hello", last: "Hello"},
		{name: "longer retry", wire: start + text("Hel") + retry + start + text("He") + text("llo") + said("Hello") + claudeDone("Hello"),
			live: "Hel|lo", body: "Hello", last: "Hello"},
		{name: "different retry", wire: said("A") + start + text("Hel") + retry + start + text("H") + text("i") + text("!") + said("Hi!") + claudeDone("Hi!"),
			live: "A|Hel|\n\nHi|!", body: "AHi!", last: "Hi!"},
		{name: "retry without partial events", wire: start + text("Hel") + retry + said("Hello") + claudeDone("Hello"),
			live: "Hel|lo", body: "Hello", last: "Hello"},
		{name: "retry answers in the result", wire: start + text("Hel") + retry + start + claudeDone("Hello"),
			live: "Hel|lo", body: "Hello", last: "Hello"},
		{name: "shorter retry", wire: start + text("Hello") + retry + start + text("Hel") + said("Hel") + claudeDone("Hel"),
			live: "Hello", body: "Hel", last: "Hel"},
		{name: "two retries", wire: start + text("Hel") + retry + start + text("H") + retry + start + text("Hell") + said("Hell") + claudeDone("Hell"),
			live: "Hel|l", body: "Hell", last: "Hell"},
		{name: "retry confirms its blocks separately", wire: start + text("one") + text("two") + retry + said("one") + said("two") + claudeDone("two"),
			live: "one|two", body: "onetwo", last: "two"},
		{name: "retry streams and confirms its blocks separately", wire: start + text("one") + text("two") + retry + start + text("one") + text("two") + text("!") + said("one") + said("two!") + claudeDone("two!"),
			live: "one|two|!", body: "onetwo!", last: "two!"},
		{name: "result completes partial text", wire: said("A") + start + text("Hel") + claudeDone("Hello"),
			live: "A|Hel|lo", body: "AHello", last: "Hello"},
		{name: "result is shorter than partial text", wire: start + text("Hello") + claudeDone("Hel"),
			live: "Hello", body: "Hel", last: "Hel"},
		{name: "result alone completes a retry", wire: said("A") + start + text("Hel") + retry + start + claudeDone("Hello"),
			live: "A|Hel|lo", body: "AHello", last: "Hello"},
		{name: "result repeats a confirmed block", wire: start + text("one") + said("one") + text("tw") + claudeDone("onetwo"),
			live: "one|tw|o", body: "onetwo", last: "onetwo"},
		{name: "interrupted after a shorter retry", wire: start + text("Hello") + retry + start + text("Hel") + said("Hel") + tool + messageStop + start,
			live: "Hello", body: "Hel", last: "Hel", fails: true},
		{name: "interrupted", wire: start + text("Hel") + text("lo"),
			live: "Hel|lo", body: "Hello", last: "Hello", fails: true},
		{name: "interrupted during a retry", wire: said("A") + start + text("Hello") + retry + start + text("Hel"),
			live: "A|Hello", body: "AHello", last: "AHello", fails: true},
		{name: "failed", wire: start + text("Hel") + stop + failed,
			live: "Hel", body: "Hel", last: "Hel", fails: true},
		{name: "diagnostic keeps partial text", wire: start + text("Hel") + stop + busy + failed,
			live: "Hel|API Error: 500 busy", body: "HelAPI Error: 500 busy", last: "HelAPI Error: 500 busy", fails: true},
		{name: "rate limit keeps partial text", wire: start + text("Hel") + stop + limited + failed,
			live: "Hel", body: "Hel", last: "Hel", fails: true},
		{name: "subagent", wire: child(start) + child(text("private")) + child(think("private")) + child(said("private")) + said("ok") + claudeDone("ok"),
			live: "ok", body: "ok", last: "ok"},
		{name: "subagent start does not abandon text", wire: start + text("Hel") + child(start) + text("lo") + said("Hello") + claudeDone("Hello"),
			live: "Hel|lo", body: "Hello", last: "Hello"},
		{name: "other events", wire: `{"type":"system","subtype":"ui_invalidate","event":"ui.render"}{"type":"stream_event","event":"odd"}{"type":"stream_event"}` + start + text("Hi") + `{"type":"stream_event","event":{"type":"message_delta","delta":{"stop_reason":"end_turn"}}}` + said("Hi") + claudeDone("Hi"),
			live: "Hi", body: "Hi", last: "Hi"},
		{name: "thinking", wire: start + think("a") + think("b") + thought("ab") + stop + think("c\n\n") + thought("c\n\n") + stop + text("x") + said("x") + claudeDone("x"),
			live: "x", body: "x", last: "x", thoughts: "a|b|\n|c\n\n"},
		{name: "thinking confirmed after its block", wire: start + think("a") + stop + think("b") + stop + thought("a") + thought("b") + said("x") + claudeDone("x"),
			live: "x", body: "x", last: "x", thoughts: "a|\n|b|\n"},
		{name: "different thinking", wire: start + think("a") + thought("b") + said("x") + claudeDone("x"),
			live: "x", body: "x", last: "x", thoughts: "a|\n|b\n"},
		{name: "restarted thinking", wire: start + think("a") + start + think("b") + thought("b") + said("x") + claudeDone("x"),
			live: "x", body: "x", last: "x", thoughts: "a|\n|b|\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var live, thoughts []string
			hooks := agent.Hooks{
				Text:     func(v string) { live = append(live, v) },
				Thinking: func(v string) { thoughts = append(thoughts, v) },
			}
			// Nothing before the prompt was sent belongs to this turn.
			wire := start + text("stale") + think("stale") + claudeOpen + tt.wire
			out, err := script(wire).run(t, "claude", request(), hooks)
			if (err != nil) != tt.fails || errors.Is(err, agent.ErrConnectionLost) {
				t.Fatal(err)
			}
			if got := strings.Join(live, "|"); got != tt.live {
				t.Errorf("live %q", got)
			}
			if got := strings.Join(thoughts, "|"); got != tt.thoughts {
				t.Errorf("thoughts %q", got)
			}
			if out.Text != tt.body || out.FinalText() != tt.last {
				t.Errorf("saved %q, final %q", out.Text, out.FinalText())
			}
		})
	}
}

func TestClaudePartialTextIsBounded(t *testing.T) {
	big := strings.Repeat("a", maxReply-1)
	for _, tail := range []string{
		claudeDelta("text", "bc"),
		claudeBlock("text", big+"bc"),
		claudeStart + claudeDelta("text", big) + claudeDelta("text", "bc"),
	} {
		wire := claudeOpen + claudeStart + claudeDelta("text", big) + tail
		out, err := script(wire).run(t, "claude", request(), agent.Hooks{})
		if err == nil || !strings.Contains(err.Error(), "exceeds 1 MiB") || out.Text != big {
			t.Fatal(len(out.Text), err)
		}
	}
}

func TestClaudeInterruptedStreamReturnsTheReadError(t *testing.T) {
	out, err := script(claudeOpen+claudeStart+claudeDelta("text", "Hel")).run(t, "claude", request(), agent.Hooks{})
	if !errors.Is(err, io.EOF) || out.Text != "Hel" {
		t.Fatal(out, err)
	}
}
