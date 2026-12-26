package provider

import (
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

type acpOption struct{ OptionID, Kind string }

type permissionOptions struct{ allow, reject string }

// The ACP option ID is the entire answer. Even an ignored option must
// not share an ID with an option hive can send. Ambiguity cancels.
func oneShotOptions(options []acpOption) permissionOptions {
	var result permissionOptions
	seen := make(map[string]bool, len(options))
	for _, o := range options {
		if strings.TrimSpace(o.OptionID) == "" || seen[o.OptionID] {
			return permissionOptions{}
		}
		seen[o.OptionID] = true
		switch o.Kind {
		case "allow_once":
			if result.allow != "" {
				return permissionOptions{}
			}
			result.allow = o.OptionID
		case "reject_once":
			if result.reject != "" {
				return permissionOptions{}
			}
			result.reject = o.OptionID
		}
	}
	return result
}

// An empty result is an ACP cancellation. No prompt is shown outside the
// active turn, even for a well-formed request with valid one-shot choices.
func agyPermission(raw json.RawMessage, prompting bool, session, run string, h agent.Hooks) string {
	choice, _ := agyPermissionWithMode(raw, prompting, session, agent.Request{Key: run}, h)
	return choice
}

func agyPermissionWithMode(raw json.RawMessage, prompting bool, session string, r agent.Request, h agent.Hooks) (choice string, allowed bool) {
	var req struct {
		SessionID string
		ToolCall  struct {
			Name, Title string
			RawInput    json.RawMessage
		}
		Options []acpOption
	}
	if !prompting || strings.TrimSpace(session) == "" || !utf8.Valid(raw) || decode(raw, &req) != nil || req.SessionID != session {
		return "", false
	}
	opt := oneShotOptions(req.Options)
	input := string(req.ToolCall.RawInput)
	if opt.allow != "" && strings.TrimSpace(req.ToolCall.Title) != "" && input != "" && input != "null" {
		if name := agyTool(req.ToolCall.Name, req.ToolCall.RawInput); name != "" {
			req.ToolCall.Title = name
		}
		if r.Permission == policy.Auto || agyAsksItself(r, req.ToolCall.Name, req.ToolCall.RawInput) || h.Ask(r.Key, "agy "+req.ToolCall.Title, input) {
			return opt.allow, true
		}
	}
	return opt.reject, false
}

func agyAsksItself(r agent.Request, name string, input json.RawMessage) bool {
	if tool, ok := strings.CutPrefix(name, "mcp_hive_"); ok {
		return asksItself(r, "hive", tool)
	}
	var call struct{ ServerName, ToolName string }
	return name == "call_mcp_tool" && json.Unmarshal(input, &call) == nil && asksItself(r, call.ServerName, call.ToolName)
}

// agyTool names an MCP tool like the other CLIs do. The title is the same for
// every tool, so allowing one for the session would allow them all.
func agyTool(name string, input json.RawMessage) string {
	var call struct{ ServerName, ToolName string }
	if name != "call_mcp_tool" || json.Unmarshal(input, &call) != nil || call.ServerName == "" || call.ToolName == "" {
		return ""
	}
	return "mcp__" + call.ServerName + "__" + call.ToolName
}
