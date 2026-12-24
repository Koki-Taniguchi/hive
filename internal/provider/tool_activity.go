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
	if trace.Details || k == activity.Command || k == activity.Read || k == activity.Edit {
		var args struct {
			Command, Path, Pattern, Query string
			FilePath                      string `json:"file_path"`
		}
		if json.Unmarshal(raw, &args) == nil {
			switch k {
			case activity.MCP:
				detail = serviceLabel(name, raw)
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
		// A command without its text must not save the tool name as a script.
		if detail == "" && k != activity.Command {
			detail = name
		}
	}
	trace.StartNamed(id, k, name, detail)
}

// serviceLabel names the service and its tool, but no other argument.
func serviceLabel(tool string, raw json.RawMessage) string {
	var args struct{ Service, Tool string }
	if !activity.ServiceTool(tool) || json.Unmarshal(raw, &args) != nil || args.Service == "" {
		return ""
	}
	switch {
	case tool == "mcp__hive__service_call":
		return args.Service + ": " + args.Tool
	case args.Tool != "":
		return args.Service + ": how to use " + args.Tool
	}
	return args.Service + ": find tools"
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

// failureOutput is the reason that a failed tool gave. Other results of tools
// that are not commands stay hidden.
func failureOutput(trace *activity.Trace, content json.RawMessage) string {
	if !trace.Details {
		return ""
	}
	text := commandText(content)
	return strings.TrimSuffix(strings.TrimPrefix(text, "<tool_use_error>"), "</tool_use_error>")
}

func resultState(failed bool) activity.State {
	if failed {
		return activity.Failed
	}
	return activity.Completed
}

func claudeResults(trace *activity.Trace, message json.RawMessage) {
	claudeResultsWithDiffs(trace, message, nil)
}

func claudeResultsWithDiffs(trace *activity.Trace, message json.RawMessage, editDiffs map[string]string) {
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
			out := toolOutput(trace, v.ID, v.Content)
			if out == "" && !v.Failed && editDiffs != nil {
				out = editDiffs[v.ID]
			}
			delete(editDiffs, v.ID)
			if out == "" && v.Failed {
				out = failureOutput(trace, v.Content)
			}
			trace.End(v.ID, "", resultState(v.Failed), nil, "", out)
		}
	}
}

func (m piPacket) toolEvent(trace *activity.Trace) {
	m.toolEventWithDiffs(trace, nil)
}

func (m piPacket) toolEventWithDiffs(trace *activity.Trace, editDiffs map[string]string) {
	switch m.Type {
	case "tool_execution_start":
		startTool(trace, m.ToolCallID, m.ToolName, m.Args)
		if trace.Details && editDiffs != nil && m.ToolCallID != "" && namedTool(m.ToolName) == activity.Edit {
			if diff := editDiffPreview(m.ToolName, m.Args); diff != "" {
				editDiffs[m.ToolCallID] = diff
			}
		}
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
		out := toolOutput(trace, m.ToolCallID, result.Content)
		if out == "" && s == activity.Completed && editDiffs != nil {
			out = editDiffs[m.ToolCallID]
		}
		delete(editDiffs, m.ToolCallID)
		if out == "" && s == activity.Failed {
			out = failureOutput(trace, result.Content)
		}
		label := m.ToolName
		if k == activity.Command {
			label = ""
		}
		trace.EndNamed(m.ToolCallID, k, m.ToolName, s, nil, label, out)
	}
}

type acpTool struct {
	SessionUpdate, ToolCallID, Kind, Status, Title string
	Name                                           string
	Content, RawInput                              json.RawMessage
}

// mcpTool gives the MCP calls of agy the names that the other CLIs use.
func (v acpTool) mcpTool() (name string, args json.RawMessage) {
	if tool, ok := strings.CutPrefix(v.Name, "mcp_hive_"); ok {
		return "mcp__hive__" + tool, v.RawInput
	}
	var call struct {
		ServerName, ToolName string
		Arguments            json.RawMessage
	}
	if v.Name != "call_mcp_tool" || json.Unmarshal(v.RawInput, &call) != nil || call.ServerName == "" || call.ToolName == "" {
		return "", nil
	}
	return "mcp__" + call.ServerName + "__" + call.ToolName, call.Arguments
}

func (v acpTool) kind() activity.Kind {
	if name, _ := v.mcpTool(); name != "" {
		return activity.MCP
	}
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
		if name, args := v.mcpTool(); name != "" {
			startTool(trace, id, name, args)
			return
		}
		trace.Start(id, k, v.Title)
	case "completed", "failed":
		out := toolOutput(trace, id, v.Content)
		if out == "" && v.Status == "completed" && trace.Details {
			out = acpEditDiff(v.Content)
		}
		if out == "" && v.Status == "failed" {
			out = failureOutput(trace, v.Content)
		}
		name, _ := v.mcpTool()
		trace.EndNamed(id, k, name, resultState(v.Status == "failed"), nil, v.Title, out)
	case "cancelled":
		trace.End(id, k, activity.Interrupted, nil, v.Title, "")
	}
}
