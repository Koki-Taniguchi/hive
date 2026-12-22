package provider

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
)

const activityCodexOpen = `
{"id":1,"result":{}}
{"id":2,"result":{"thread":{"id":"native-id"}}}
{"id":3,"result":{"turn":{"id":"T"}}}
`
const activityCodexEnd = `
{"method":"turn/completed","params":{"threadId":"native-id","turn":{"id":"T","status":"completed"}}}
`

func TestUnknownItemCannotCloseACommandWithTheSameID(t *testing.T) {
	v := codexTurn{out: new(answer)}
	v.activityItem(codexItem{Type: "commandExecution", ID: "x", Command: "pwd"}, false)
	for _, kind := range []string{"reasoning", "agentMessage", "unknown", ""} {
		v.activityItem(codexItem{Type: kind, ID: "x", Status: "completed"}, true)
		if !v.out.trace.CommandRunning("x") {
			t.Errorf("command ended by %q", kind)
		}
	}
	v.activityItem(codexItem{Type: "commandExecution", ID: "x", Status: "completed"}, true)
	if v.out.trace.CommandRunning("x") {
		t.Fatal("missing completion")
	}
	if (codexItem{Type: "webSearch"}).toolName() != "WebSearch" || (codexItem{Type: "imageView"}).toolName() != "ImageView" || (codexItem{Type: "unknown"}).toolName() != "" {
		t.Fatal("unexpected codex toolName")
	}
}

func TestCodexLiveCommand(t *testing.T) {
	raw := activityCodexOpen + `
{"method":"item/started","params":{"threadId":"other","turnId":"T","item":{"type":"commandExecution","id":"c","command":"wrong"}}}
{"method":"item/started","params":{"threadId":"native-id","turnId":"T","item":{"type":"commandExecution","id":"c","command":"pwd","status":"inProgress"}}}
{"method":"item/commandExecution/outputDelta","params":{"threadId":"native-id","turnId":"old","itemId":"c","delta":"stale"}}
{"method":"item/commandExecution/outputDelta","params":{"threadId":"native-id","turnId":"T","itemId":"unknown","delta":"bad"}}
{"method":"item/commandExecution/outputDelta","params":{"threadId":"native-id","turnId":"T","itemId":"c","delta":"directory"}}
{"method":"item/started","params":{"threadId":"native-id","turnId":"T","item":{"type":"reasoning","id":"hidden","text":"hidden"}}}
{"method":"item/completed","params":{"threadId":"native-id","turnId":"T","item":{"type":"commandExecution","id":"c","aggregatedOutput":"directory","exitCode":0,"status":"completed"}}}
{"method":"item/completed","params":{"threadId":"native-id","turnId":"T","item":{"type":"commandExecution","id":"d","command":"test","aggregatedOutput":"error","exitCode":1,"status":"failed"}}}
{"method":"item/completed","params":{"threadId":"native-id","turnId":"T","item":{"type":"mcpToolCall","id":"m","tool":"memory_read","arguments":{"content":"hidden"},"aggregatedOutput":"hidden","status":"completed"}}}
{"method":"item/started","params":{"threadId":"native-id","turnId":"T","item":{"type":"fileChange","id":"patch","status":"inProgress"}}}
`
	for _, finish := range []bool{false, true} {
		full := raw
		if finish {
			full += activityCodexEnd
		}
		var events []activity.Event
		out, err := script(full).run(t, "codex", request(), agent.Hooks{Details: true, Activity: func(e activity.Event) { events = append(events, e) }})
		if finish != (err == nil) || out.Text != "" || len(events) != 7 || events[0].Input != "pwd" || !events[1].Delta || events[1].Output != "directory" || events[2].Output != "" || events[3].Input != "test" || events[3].Output != "error" || events[4].Input != "memory_read" || events[4].Output != "" || events[5].Item.State != activity.Running || events[6].Item.State != activity.Interrupted {
			t.Fatal(events, out, err)
		}
		want := []activity.Item{
			{Number: 1, Kind: activity.Command, State: activity.Completed, ExitCode: new(0)},
			{Number: 2, Kind: activity.Command, State: activity.Failed, ExitCode: new(1)},
			{Number: 3, Kind: activity.MCP, State: activity.Completed},
			{Number: 4, Kind: activity.Edit, State: activity.Interrupted},
		}
		if !reflect.DeepEqual(out.Activity.Items, want) {
			t.Fatal(out)
		}
		a, _ := json.Marshal(out.Activity)
		if out.Activity.Headings[1].Subject != "pwd" || out.Activity.Headings[3].Tool != "memory_read" {
			t.Fatal(out.Activity.Headings)
		}
		if out.Activity.Scripts[1] != "pwd" || out.Activity.Scripts[2] != "test" || len(out.Activity.Scripts) != 2 {
			t.Fatal(out.Activity.Scripts)
		}
		for _, value := range []string{"directory", "hidden", "native-id", "error", "patch"} {
			if strings.Contains(string(a), value) {
				t.Fatal(string(a))
			}
		}
	}
}

func TestCodexCallClassification(t *testing.T) {
	for _, tt := range []struct {
		name, status string
		kind         activity.Kind
		detail       string
		state        activity.State
	}{
		{"commandExecution", "declined", activity.Command, "cmd", activity.Declined},
		{"commandExecution", "", activity.Command, "cmd", activity.Unknown},
		{"fileChange", "failed", activity.Edit, "", activity.Failed},
		{"collabAgentToolCall", "interrupted", activity.Delegate, "agent", activity.Interrupted},
		{"collabToolCall", "completed", activity.Delegate, "agent", activity.Completed},
		{"webSearch", "", activity.Search, "query", activity.Completed},
		{"imageView", "", activity.Read, "image", activity.Completed},
		{"imageView", "unrecognized", activity.Read, "image", activity.Unknown},
		{"dynamicToolCall", "completed", activity.Other, "agent", activity.Completed},
	} {
		v := codexItem{Type: tt.name, Command: "cmd", Query: "query", Path: "image", Tool: "agent", Status: tt.status}
		if k, d := v.detail(); k != tt.kind || d != tt.detail || v.state() != tt.state {
			t.Fatal(tt, k, d, v.state())
		}
	}
	if (codexItem{Status: "completed", Success: new(false)}).state() != activity.Failed {
		t.Fatal("unsuccessful dynamic tool")
	}
}

func TestSuccessfulCompletedItem(t *testing.T) {
	yes := true
	if (codexItem{Status: "completed", Success: &yes}).state() != activity.Completed {
		t.Fatal("wrong status")
	}
}

func TestNonToolItemsExposeNoDetail(t *testing.T) {
	for _, tag := range []string{"reasoning", "agentMessage", "userMessage", "unknown"} {
		item := codexItem{Type: tag, Text: "private", Command: "command", Query: "query", Tool: "unknown"}
		if kind, detail := item.detail(); kind != "" || detail != "" {
			t.Errorf("%q became activity %q with detail %q", tag, kind, detail)
		}
	}
}
