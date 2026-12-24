package provider

import (
	"encoding/json"

	"github.com/Koki-Taniguchi/hive/internal/activity"
)

type codexItem struct {
	ID, Type, Text, Status, Phase                string
	Server                                       string
	Changes, Arguments                           json.RawMessage
	Command, AggregatedOutput, Tool, Query, Path string
	ExitCode                                     *int
	Success                                      *bool
	Error                                        json.RawMessage
	Result                                       struct{ Content json.RawMessage }
}

// Keep reasoning items out of tool activity, and keep raw MCP arguments,
// child prompts and native thread IDs out of the display stream, even when a
// client requests tool details.
func (v codexItem) detail() (activity.Kind, string) {
	switch v.Type {
	case "commandExecution":
		return activity.Command, v.Command
	case "fileChange":
		return activity.Edit, fileChangeSummary(v.Changes)
	case "mcpToolCall":
		if label := serviceLabel(v.toolName(), v.Arguments); label != "" {
			return activity.MCP, label
		}
		return activity.MCP, v.Tool
	case "dynamicToolCall":
		return activity.Other, v.Tool
	case "collabAgentToolCall", "collabToolCall":
		return activity.Delegate, v.Tool
	case "webSearch":
		return activity.Search, v.Query
	case "imageView":
		return activity.Read, v.Path
	case "imageGeneration", "sleep", "contextCompaction":
		return activity.Other, ""
	}
	return "", ""
}

func (v codexItem) state() activity.State {
	switch v.Status {
	case "completed":
		if v.Success != nil && !*v.Success {
			return activity.Failed
		}
		return activity.Completed
	case "failed":
		return activity.Failed
	case "declined":
		return activity.Declined
	case "interrupted":
		return activity.Interrupted
	}
	// Some items have no separate status. A completion is sufficient for
	// these, while an unknown command status does not establish success.
	if v.Status == "" && (v.Type == "webSearch" || v.Type == "imageView" || v.Type == "sleep" || v.Type == "contextCompaction") {
		return activity.Completed
	}
	return activity.Unknown
}

func (v codexItem) toolName() string {
	switch v.Type {
	case "commandExecution":
		return "Bash"
	case "fileChange":
		return "Edit"
	case "webSearch":
		return "WebSearch"
	case "imageView":
		return "ImageView"
	case "imageGeneration":
		return "ImageGeneration"
	case "sleep":
		return "Sleep"
	case "contextCompaction":
		return "ContextCompaction"
	case "mcpToolCall":
		if v.Server == "hive" && v.Tool != "" {
			return "mcp__hive__" + v.Tool
		}
		return v.Tool
	case "dynamicToolCall", "collabAgentToolCall", "collabToolCall":
		return v.Tool
	}
	return ""
}

func (s *codexTurn) activityItem(v codexItem, end bool) {
	k, detail := v.detail()
	if k == "" {
		return
	}
	tool := v.toolName()
	if !end {
		s.out.trace.StartNamed(v.ID, k, tool, detail)
		return
	}
	var output string
	if k == activity.Command && !s.outputSent[v.ID] {
		output = v.AggregatedOutput
	} else if k == activity.Edit && s.out.trace.Details {
		output = s.patches.take(v.ID)
		if output == "" && len(v.Changes) > 0 {
			output = patchText(s.req.Dir, v.Changes)
		}
	}
	if output == "" && v.Type == "mcpToolCall" && v.state() == activity.Failed {
		var failure struct{ Message string }
		_ = json.Unmarshal(v.Error, &failure)
		if output = failure.Message; output == "" {
			output = failureOutput(&s.out.trace, v.Result.Content)
		}
	}
	s.out.trace.EndNamed(v.ID, k, tool, v.state(), v.ExitCode, detail, output)
}
