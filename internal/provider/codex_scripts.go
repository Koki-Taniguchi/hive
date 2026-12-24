package provider

import (
	"encoding/json"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/activity"
)

// codexScripts finds the model's tool calls that Codex does not report as
// items: the scripts of its exec tool and a few built-in tools. For a script,
// Codex reports the commands and tools that it calls, but not its errors.
type codexScripts struct {
	calls map[string]*codexScript
	last  *codexScript // of exec
}

type codexScript struct {
	name, text string
	items      int // calls that already have their own lines
}

func (s *codexScripts) itemStarted(v codexItem) {
	if k, _ := v.detail(); k == "" {
		return
	}
	if s.last != nil {
		s.last.items++
	}
	for _, call := range s.calls {
		call.items++
	}
}

func (s *codexScripts) record(trace *activity.Trace, raw json.RawMessage) {
	var v struct {
		Item struct {
			Type, Name string
			Input      json.RawMessage
			CallID     string `json:"call_id"`
			Output     json.RawMessage
		}
	}
	if json.Unmarshal(raw, &v) != nil || v.Item.CallID == "" {
		return
	}
	p := v.Item
	var call *codexScript
	switch {
	case p.Type == "custom_tool_call" && p.Name == "exec":
		call = &codexScript{name: "Script"}
		_ = json.Unmarshal(p.Input, &call.text)
		s.last = call
	case p.Type == "function_call" && p.Name == "wait":
		if call = s.last; call == nil { // the script that was still running
			return
		}
	case (p.Type == "custom_tool_call" || p.Type == "function_call") && p.Name != "":
		call = &codexScript{name: p.Name}
	default:
		if call := s.calls[p.CallID]; call != nil && strings.HasSuffix(p.Type, "_call_output") {
			delete(s.calls, p.CallID)
			call.finish(trace, p.CallID, p.Output)
		}
		return
	}
	if s.calls == nil {
		s.calls = map[string]*codexScript{}
	}
	s.calls[p.CallID] = call
}

func (s *codexScript) finish(trace *activity.Trace, id string, raw json.RawMessage) {
	if s.name != "Script" {
		if s.items > 0 {
			return
		}
		// These results have no status, only a text such as "collab spawn failed: …".
		text := commandText(raw)
		first, _, _ := strings.Cut(text, "\n")
		if strings.Contains(first, "failed: ") {
			trace.EndNamed(id, activity.Other, s.name, activity.Failed, nil, "", text)
		} else {
			trace.EndNamed(id, activity.Other, s.name, activity.Completed, nil, "", "")
		}
		return
	}
	var parts []struct{ Text string }
	if json.Unmarshal(raw, &parts) != nil || len(parts) == 0 {
		return
	}
	var output strings.Builder
	for _, part := range parts[1:] {
		output.WriteString(part.Text)
	}
	state := activity.Failed
	if !strings.HasPrefix(parts[0].Text, "Script failed") {
		if !strings.HasPrefix(parts[0].Text, "Script completed") || s.items > 0 {
			return
		}
		state = activity.Completed
	}
	trace.EndNamed(id, activity.Other, "Script", state, nil, strings.TrimSpace(s.text), strings.TrimPrefix(output.String(), "Script error:\n"))
}
