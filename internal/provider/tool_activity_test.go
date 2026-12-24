package provider

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
)

func TestToolActivityAcrossCLIs(t *testing.T) {
	for name, stream := range map[string]string{
		"claude": `
 {"type":"assistant","message":{"content":[{"type":"tool_use","id":"pre","name":"Edit"}]}}
 {"type":"control_response","response":{"request_id":"init","subtype":"success"}}
 {"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash","id":"cmd","input":{"command":"pwd","private":"leak"}},{"type":"tool_use","name":"Read","id":"file","input":{"file_path":"README.md"}}]}}
 {"type":"assistant","parent_tool_use_id":"task","message":{"content":[{"type":"text","text":"leak"}]}}
 {"type":"user","parent_tool_use_id":"task","message":{"content":[{"type":"tool_result","tool_use_id":"cmd","is_error":true,"content":"leak"}]}}
 {"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"cmd","content":"my directory"},{"type":"tool_result","tool_use_id":"file","is_error":true,"content":"missing"}]}}
 {"type":"result","subtype":"success","result":"OK"}
 `,
		"pi": `
 {"type":"tool_execution_start","toolCallId":"pre","toolName":"edit"}
 {"type":"response","id":"state","success":true,"data":{}}
 {"type":"tool_execution_start","toolCallId":"cmd","toolName":"bash","args":{"command":"pwd","env":"leak"}}
 {"type":"tool_execution_start","toolCallId":"file","toolName":"read","args":{"path":"README.md"}}
 {"type":"tool_execution_end","toolCallId":"cmd","toolName":"bash","isError":false,"result":{"content":[{"type":"thinking","text":"leak"},{"type":"text","text":"my directory"}]}}
 {"type":"tool_execution_end","toolCallId":"file","toolName":"read","isError":true,"result":{"content":[{"type":"text","text":"missing"}]}}
 {"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"OK"}]}}
 {"type":"agent_settled"}
 {"type":"tool_execution_start","toolCallId":"stale","toolName":"bash"}
 {"type":"response","id":"turn","success":true}
 `,
		"agy": `
 {"id":1,"result":{"protocolVersion":1}}
 {"id":2,"result":{"sessionId":"session"}}
 {"method":"session/update","params":{"sessionId":"other","update":{"sessionUpdate":"tool_call","kind":"execute","toolCallId":"wrong","title":"leak"}}}
 {"method":"session/update","params":{"sessionId":"session","update":{"sessionUpdate":"tool_call","kind":"execute","toolCallId":"cmd","status":"pending","title":"pwd","rawInput":{"extra":"leak"}}}}
 {"method":"session/update","params":{"sessionId":"session","update":{"sessionUpdate":"tool_call","kind":"read","toolCallId":"file","status":"in_progress","title":"README.md"}}}
 {"method":"session/update","params":{"sessionId":"session","update":{"sessionUpdate":"tool_call_update","toolCallId":"cmd","status":"completed","content":[{"type":"content","content":{"type":"text","text":"my directory"}},{"type":"diff","text":"leak"}]}}}
 {"method":"session/update","params":{"sessionId":"session","update":{"sessionUpdate":"tool_call_update","toolCallId":"file","status":"failed","rawOutput":"leak"}}}
 {"method":"session/update","params":{"sessionId":"session","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"OK"}}}}
 {"id":3,"result":{"stopReason":"end_turn"}}
 `,
	} {
		for _, details := range []bool{true, false} {
			var got []activity.Event
			out, err := script(stream).run(t, name, request(), agent.Hooks{Details: details, Activity: func(e activity.Event) { got = append(got, e) }})
			start := activity.Item{Number: 1, Kind: activity.Command, State: activity.Running}
			read := activity.Item{Number: 2, Kind: activity.Read, State: activity.Running}
			done, failed := start, read
			done.State, failed.State = activity.Completed, activity.Failed
			want := []activity.Event{{Item: start}, {Item: read}, {Item: done}, {Item: failed}}
			switch name {
			case "claude":
				want[0].Tool, want[1].Tool, want[2].Tool, want[3].Tool = "Bash", "Read", "Bash", "Read"
			case "pi":
				want[0].Tool, want[1].Tool, want[2].Tool, want[3].Tool = "bash", "read", "bash", "read"
			}
			label, file := activity.Heading{Subject: "pwd"}, activity.Heading{Subject: "README.md"}
			if want[0].Tool != "" {
				label.Tool = "Bash"
			}
			want[0].Heading, want[1].Heading, want[2].Heading, want[3].Heading = label, file, label, file
			if details {
				want[0].Input = "pwd"
				want[1].Input = "README.md"
				want[2].Output = "my directory"
				if name != "agy" { // rawOutput stays hidden
					want[3].Output = "missing"
				}
			}
			if err != nil || out.Text != "OK" || !reflect.DeepEqual(got, want) || !reflect.DeepEqual(out.Activity.Items, []activity.Item{done, failed}) {
				t.Fatal(name, details, got, out, err)
			}
		}
	}
}

func TestToolLabels(t *testing.T) {
	for _, tt := range []struct {
		name, input string
		k           activity.Kind
		want        string
	}{
		{"Edit", `{"path":"one","old_string":"leak"}`, activity.Edit, "one"},
		{"Agent", `{"prompt":"leak"}`, activity.Delegate, "Agent"},
		{"mcp__hive__memory_write", `{"text":"leak"}`, activity.MCP, "mcp__hive__memory_write"},
		{"WebSearch", `{"query":"question"}`, activity.Search, "question"},
		{"Grep", `{"pattern":"regex"}`, activity.Search, "regex"},
		{"custom", `[]`, activity.Other, "custom"},
		{"Other", `{"command":"leak"}`, activity.Other, "Other"},
	} {
		var start activity.Event
		tr := activity.Trace{Details: true, Observe: func(e activity.Event) { start = e }}
		startTool(&tr, "x", "", nil)
		startTool(&tr, "x", tt.name, []byte(tt.input))
		if start.Item.Kind != tt.k || start.Input != tt.want {
			t.Fatal(tt, start)
		}
	}
	for k, want := range map[string]activity.Kind{"move": activity.Edit, "edit": activity.Edit, "delete": activity.Edit, "search": activity.Search, "fetch": activity.Search, "unknown": activity.Other, "": activity.Other} {
		if (acpTool{Kind: k, SessionUpdate: "tool_call"}).kind() != want {
			t.Fatal(k)
		}
	}
	var tr activity.Trace
	(acpTool{ToolCallID: "a", Status: "cancelled", Kind: "move"}).record(&tr)
	(acpTool{ToolCallID: "b", Status: "invalid"}).record(&tr)
	(piPacket{ToolCallID: "p", ToolName: "grep", Type: "tool_execution_end"}).toolEvent(&tr)
	(piPacket{ToolCallID: "z", Type: "tool_execution_end"}).toolEvent(&tr)
	log := tr.Close()
	if len(log.Items) != 2 || log.Items[0].State != activity.Interrupted || log.Items[1].State != activity.Unknown {
		t.Fatal(log)
	}
	large := strings.Repeat("x", activity.MaxDetail)
	raw, _ := json.Marshal([]object{{"type": "text", "text": large}, {"type": "text", "text": "ignored"}})
	if commandText(raw) != large || commandText([]byte("{}")) != "" {
		t.Fatal("tool output limits")
	}
}

func TestCommandTextSkipsNonTextBlocks(t *testing.T) {
	raw := json.RawMessage(`[{"type":"image","content":{"type":"text","text":"ignored"}},{"type":"content","content":{"type":"binary","text":"ignored"}},{"type":"content","content":{"type":"text","text":"yes"}}]`)
	if commandText(raw) != "yes" {
		t.Fatal(commandText(raw))
	}
}

func TestCommandTextStopsAfterBlockReachesLimit(t *testing.T) {
	for _, n := range []int{activity.MaxDetail - 1, activity.MaxDetail} {
		txt := strings.Repeat("a", n)
		b := json.RawMessage(`[{"type":"text","text":"` + txt + `"},{"type":"text","text":"tail"}]`)
		if n < activity.MaxDetail {
			txt += "tail"
		}
		if commandText(b) != txt {
			t.Fatal(n)
		}
	}
}

func TestOutputRequiresDetailAndActiveCommand(t *testing.T) {
	raw := json.RawMessage(`"yes"`)
	var tr activity.Trace
	tr.Start("a", activity.Command, "")
	if toolOutput(&tr, "a", raw) != "" {
		t.Fatal("detail without opt-in")
	}
	tr.Details = true
	if toolOutput(&tr, "a", raw) != "yes" || toolOutput(&tr, "unknown", raw) != "" {
		t.Fatal("missing tool scope")
	}
}

func TestOnlyMatchingToolResultsFinishCommands(t *testing.T) {
	var tr activity.Trace
	tr.Start("a", activity.Command, "")
	claudeResults(&tr, json.RawMessage(`{"content":[{"type":"text","tool_use_id":"a","content":"irrelevant"}]}`))
	if !tr.CommandRunning("a") {
		t.Fatal("ended on non-result")
	}
	piPacket{ToolCallID: "a", ToolName: "read", Type: "tool_execution_end"}.toolEvent(&tr)
	if !tr.CommandRunning("a") {
		t.Fatal("wrong tool closed a command")
	}
	piPacket{ToolCallID: "a", Type: "tool_execution_end"}.toolEvent(&tr)
	if tr.CommandRunning("a") {
		t.Fatal("missing end")
	}
}

func TestNamedToolClassification(t *testing.T) {
	for _, tc := range []struct {
		want  activity.Kind
		names string
	}{
		{activity.Command, "Bash PowerShell"},
		{activity.Read, "Read ls"},
		{activity.Edit, "Write Edit MultiEdit NotebookEdit"},
		{activity.Search, "Grep Glob Find WebSearch WebFetch"},
		{activity.Delegate, "Agent Task"},
		{activity.MCP, "mcp__hive__thread_read mcp__local__Bash"},
		{activity.Other, "Executor bash-extra unknown"},
	} {
		for name := range strings.FieldsSeq(tc.names) {
			t.Run(name, func(t *testing.T) {
				if got := namedTool(name); got != tc.want {
					t.Fatalf("got %q want %q", got, tc.want)
				}
			})
		}
	}
}

func TestACPCommandCancellationRetainsNoOutput(t *testing.T) {
	var events []activity.Event
	tr := activity.Trace{Details: true, Observe: func(e activity.Event) { events = append(events, e) }}
	acpTool{SessionUpdate: "tool_call", ToolCallID: "T", Kind: "execute", Title: "cmd"}.record(&tr)
	acpTool{SessionUpdate: "tool_call_update", ToolCallID: "T", Status: "cancelled", Content: json.RawMessage(`"partial"`)}.record(&tr)
	if len(events) != 2 || events[1].Item.State != activity.Interrupted || events[1].Output != "" {
		t.Fatal(events)
	}
}

func TestToolNameIsNeverSavedAsScript(t *testing.T) {
	var tr activity.Trace
	tr.Details = true
	startTool(&tr, "a", "Bash", []byte(`{}`))
	failed := false
	(piPacket{ToolCallID: "b", ToolName: "bash", Type: "tool_execution_end", IsError: &failed}).toolEvent(&tr)
	if log := tr.Close(); len(log.Items) != 2 || len(log.Scripts) != 0 {
		t.Fatalf("%+v", log)
	}
}
