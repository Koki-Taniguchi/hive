package provider

import (
	"encoding/json"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/activity"
)

// Tool names are only labels. A tool named "Bash" never grants permission
// to execute anything. Both CLIs use tool_use IDs, not conversation IDs.
func namedTool(name string) activity.Kind {
	switch strings.ToLower(name) {
	case "bash", "powershell":
		return activity.Command
	case "read", "ls":
		return activity.Read
	case "write", "edit", "multiedit", "notebookedit":
		return activity.Edit
	case "grep", "glob", "find", "websearch", "webfetch":
		return activity.Search
	case "agent", "task":
		return activity.Delegate
	}
	if strings.HasPrefix(name, "mcp__") {
		return activity.MCP
	}
	return activity.Other
}

// Display only a primary argument. Do not render arbitrary input objects,
// assistant reasoning, child prompts, or tool payloads such as OAuth data.
func startTool(trace *activity.Trace, id, name string, raw json.RawMessage) {
	if name == "" {
		return
	}
	k := namedTool(name)
	var detail string
	if trace.Details {
		var args struct {
			Command, Path, Pattern, Query string
			FilePath                      string `json:"file_path"`
		}
		if json.Unmarshal(raw, &args) == nil {
			switch k {
			case activity.Command:
				detail = args.Command
			case activity.Read, activity.Edit:
				detail = args.FilePath
				if detail == "" {
					detail = args.Path
				}
			case activity.Search:
				detail = args.Pattern
				if detail == "" {
					detail = args.Query
				}
			}
		}
		if detail == "" {
			detail = name
		}
	}
	trace.StartNamed(id, k, name, detail)
}

func commandText(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var blocks []struct {
		Type, Text string
		Content    struct{ Type, Text string }
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	var b strings.Builder
	for _, v := range blocks {
		switch {
		case v.Type == "text":
			b.WriteString(v.Text)
		case v.Type == "content" && v.Content.Type == "text":
			b.WriteString(v.Content.Text)
		}
		if b.Len() >= activity.MaxDetail {
			break
		}
	}
	return b.String()
}

func toolOutput(trace *activity.Trace, id string, content json.RawMessage) string {
	if trace.Details && trace.CommandRunning(id) {
		return commandText(content)
	}
	return ""
}

func resultState(failed bool) activity.State {
	if failed {
		return activity.Failed
	}
	return activity.Completed
}

func claudeResults(trace *activity.Trace, message json.RawMessage) {
	var m struct {
		Content []struct {
			Type    string
			ID      string `json:"tool_use_id"`
			Failed  bool   `json:"is_error"`
			Content json.RawMessage
		}
	}
	// Plain user messages may also carry string content.
	if json.Unmarshal(message, &m) != nil {
		return
	}
	for _, v := range m.Content {
		if v.Type == "tool_result" {
			trace.End(v.ID, "", resultState(v.Failed), nil, "", toolOutput(trace, v.ID, v.Content))
		}
	}
}

func (m piPacket) toolEvent(trace *activity.Trace) {
	switch m.Type {
	case "tool_execution_start":
		startTool(trace, m.ToolCallID, m.ToolName, m.Args)
	case "tool_execution_end":
		s := activity.Unknown
		if m.IsError != nil {
			s = resultState(*m.IsError)
		}
		var result struct{ Content json.RawMessage }
		if trace.Details {
			_ = json.Unmarshal(m.Result, &result)
		}
		var k activity.Kind
		if m.ToolName != "" {
			k = namedTool(m.ToolName)
		}
		trace.EndNamed(m.ToolCallID, k, m.ToolName, s, nil, m.ToolName, toolOutput(trace, m.ToolCallID, result.Content))
	}
}

type acpTool struct {
	SessionUpdate, ToolCallID, Kind, Status, Title string
	Content                                        json.RawMessage
}

func (v acpTool) kind() activity.Kind {
	switch v.Kind {
	case "execute":
		return activity.Command
	case "read":
		return activity.Read
	case "delete", "edit", "move":
		return activity.Edit
	case "search", "fetch":
		return activity.Search
	case "":
		if v.SessionUpdate == "tool_call_update" {
			return ""
		}
	}
	return activity.Other
}

func (v acpTool) record(trace *activity.Trace) {
	k := v.kind()
	id := v.ToolCallID
	switch v.Status {
	case "", "pending", "in_progress":
		trace.Start(id, k, v.Title)
	case "completed", "failed":
		trace.End(id, k, resultState(v.Status == "failed"), nil, v.Title, toolOutput(trace, id, v.Content))
	case "cancelled":
		trace.End(id, k, activity.Interrupted, nil, v.Title, "")
	}
}
