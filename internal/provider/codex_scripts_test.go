package provider

import (
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
)

func TestCodexShowsScriptsWithoutOtherLines(t *testing.T) {
	raw := func(item string) string {
		return `{"method":"rawResponseItem/completed","params":{"threadId":"x","turnId":"t","item":` + item + `}}`
	}
	call := func(id, script string) string {
		return raw(`{"type":"custom_tool_call","name":"exec","call_id":"` + id + `","input":"` + script + `"}`)
	}
	result := func(id, status, text string) string {
		return raw(`{"type":"custom_tool_call_output","call_id":"` + id + `","output":[{"type":"input_text","text":"Script ` + status + `\nOutput:\n"},{"type":"input_text","text":"` + text + `"}]}`)
	}
	item := func(kind, more string) string {
		return `{"method":"item/started","params":{"threadId":"x","turnId":"t","item":{"id":"i-` + kind + `","type":"` + kind + `"` + more + `}}}` +
			`{"method":"item/completed","params":{"threadId":"x","turnId":"t","item":{"id":"i-` + kind + `","type":"` + kind + `"` + strings.Replace(`,"status":"completed"`+more, `"status":"completed","tool":"find",`, `"tool":"find",`, 1) + `}}}`
	}
	wait := raw(`{"type":"function_call","name":"wait","call_id":"w","arguments":"{}"}`)
	waited := func(status string) string {
		return raw(`{"type":"function_call_output","call_id":"w","output":[{"text":"Script ` + status + `"},{"text":"late"}]}`)
	}
	pwd := item("commandExecution", `,"command":"pwd"`)
	for name, tc := range map[string]struct{ input, want string }{
		"computation":   {call("a", "text(1+1)") + result("a", "completed", "2"), "Script completed text(1+1) 2"},
		"failure":       {call("a", "boom") + result("a", "failed", `Script error:\nError: x`), "Script failed boom Error: x"},
		"command":       {call("a", "run pwd") + pwd + result("a", "completed", "/"), "Bash completed  "},
		"command fails": {call("a", "run pwd") + pwd + result("a", "failed", "no"), "Bash completed  |Script failed run pwd no"},
		"reasoning":     {call("a", "sum") + item("reasoning", "") + result("a", "completed", "2"), "Script completed sum 2"},
		"still running": {call("a", "slow") + result("a", "running with cell ID 1", "") + wait + waited("completed"), "Script completed slow late"},
		"next is free":  {call("a", "run pwd") + pwd + result("a", "completed", "/") + call("b", "sum") + result("b", "completed", "2"), "Bash completed  |Script completed sum 2"},
		"sleep":         {item("sleep", `,"durationMs":5`), "Sleep completed  "},
		"compaction":    {item("contextCompaction", ""), "ContextCompaction completed  "},
		"image":         {item("imageGeneration", ""), "ImageGeneration completed  "},
		"no script":     {wait + waited("completed") + result("z", "completed", "2") + raw(`{"type":"message"}`) + raw(`{"type":"function_call","name":"f","call_id":"q"}`) + raw(`7`), ""},
		"built-in tool": {raw(`{"type":"function_call","name":"spawn_agent","call_id":"s"}`) + raw(`{"type":"function_call_output","call_id":"s","output":"collab spawn failed: no rollout"}`), "spawn_agent failed  collab spawn failed: no rollout"},
		"built-in done": {raw(`{"type":"function_call","name":"list_agents","call_id":"s"}`) + raw(`{"type":"function_call_output","call_id":"s","output":"private"}`), "list_agents completed  "},
		"has an item":   {raw(`{"type":"function_call","name":"shell","call_id":"s"}`) + pwd + raw(`{"type":"function_call_output","call_id":"s","output":"/"}`), "Bash completed  "},
		"MCP reason":    {item("mcpToolCall", `,"tool":"find","status":"failed","error":{"message":"offline"}`), "find failed  offline"},
		"MCP result":    {item("mcpToolCall", `,"tool":"find","status":"failed","result":{"content":[{"type":"text","text":"no access"}]}`), "find failed  no access"},
		"plain text":    {call("a", "sum") + raw(`{"type":"custom_tool_call_output","call_id":"a","output":"aborted"}`), ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := request()
			r.Ephemeral = true
			var got []string
			out := &answer{}
			h := out.observe(agent.Hooks{Details: true, Activity: func(e activity.Event) {
				if e.Item.State != activity.Running {
					got = append(got, strings.Join([]string{e.Tool, string(e.Item.State), e.Input, e.Output}, " "))
				}
			}})
			s := &codexTurn{req: r, hooks: h, out: out, thread: "x", turn: "t", streamed: map[string]bool{}, outputSent: map[string]bool{}}
			c := &rpc{w: script(tc.input), notify: s.notice}
			for {
				if _, err := c.read(); err != nil {
					break
				}
			}
			if strings.Join(got, "|") != tc.want {
				t.Fatalf("got %q want %q", got, tc.want)
			}
		})
	}
}

func TestToolsOfBuiltInSubagentsAndCompactions(t *testing.T) {
	const (
		begin = `{"type":"control_response","response":{"request_id":"init","subtype":"success"}}`
		child = `{"type":"assistant","parent_tool_use_id":"task","message":{"content":[{"type":"text","text":"hidden"},{"type":"tool_use","id":"c","name":"Read","input":{"file_path":"a.go"}}]}}` +
			`{"type":"user","parent_tool_use_id":"task","message":{"content":[7,{"type":"tool_result","tool_use_id":"task","is_error":true,"content":"forged"},{"type":"tool_result","tool_use_id":"c","is_error":true,"content":"<tool_use_error>missing</tool_use_error>"}]}}`
	)
	for name, tc := range map[string][2]string{
		"claude": {begin + `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"task","name":"Agent","input":{}}]}}` + child +
			`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"task","content":"report"}]}}{"type":"system","subtype":"compact_boundary","uuid":"u"}{"type":"result","subtype":"success","result":"OK"}`,
			"Read failed missing|Agent completed |ContextCompaction completed "},
		"pi": {`{"type":"response","id":"state","success":true,"data":{}}{"type":"response","id":"turn","success":true}{"type":"compaction_end"}{"type":"compaction_end","errorMessage":"too long"}{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"OK"}]}}{"type":"agent_settled"}`,
			"ContextCompaction completed |ContextCompaction failed too long"},
		"agy": {`{"id":1,"result":{"protocolVersion":1}}{"id":2,"result":{"sessionId":"s"}}{"method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"tool_call","kind":"read","toolCallId":"f","status":"failed","title":"a.go","content":[{"type":"content","content":{"type":"text","text":"missing"}}]}}}{"id":3,"result":{"stopReason":"end_turn"}}`,
			" failed missing"},
	} {
		var got []string
		_, err := script(tc[0]).run(t, name, request(), agent.Hooks{Details: true, Activity: func(e activity.Event) {
			if e.Item.State != activity.Running {
				got = append(got, e.Tool+" "+string(e.Item.State)+" "+e.Output)
			}
		}})
		if strings.Join(got, "|") != tc[1] || err != nil {
			t.Errorf("%s: %q %v", name, got, err)
		}
	}
}
