package provider

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/meter"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

// agyModelWithEffort maps a requested Effort onto Antigravity's model-ID
// effort suffixes (-low, -medium, -high, -xhigh) when the model supports them.
func agyModelWithEffort(model string, effort policy.Effort) string {
	if model == "" || effort == "" {
		return model
	}
	suffix := string(effort)
	if effort == policy.EffortMax {
		suffix = "xhigh"
	}
	for _, existing := range []string{"-xhigh", "-high", "-medium", "-low"} {
		if base, ok := strings.CutSuffix(model, existing); ok {
			return base + "-" + suffix
		}
	}
	return model
}

func agyArgs(r agent.Request) []string {
	if r.Permission == policy.Bypass {
		return []string{"acp", "--dangerously-skip-permissions"}
	}
	return []string{"acp"}
}

func agyRun(w Wire, r agent.Request, h agent.Hooks, out *answer) error {
	c := rpc{w: w, versioned: true}
	prompting := false
	c.request = func(p packet) (any, bool) {
		if p.Method != "session/request_permission" {
			return nil, false
		}
		choice := agyPermissionWithMode(p.Params, prompting, out.Session, r.Key, r.Permission, h)
		if choice == "" {
			return object{"outcome": object{"outcome": "cancelled"}}, true
		}
		return object{"outcome": object{"outcome": "selected", "optionId": choice}}, true
	}
	var hello struct {
		ProtocolVersion   int
		AgentCapabilities struct {
			SessionCapabilities struct{ Resume json.RawMessage }
		}
	}
	if err := c.call("initialize", object{"protocolVersion": 1, "clientCapabilities": object{}, "clientInfo": object{"name": "hive", "version": "0.1.0"}}, &hello); err != nil {
		return err
	}
	if hello.ProtocolVersion != 1 {
		return errors.New("unsupported ACP version")
	}
	servers := []object{}
	if r.Servers != nil {
		for _, name := range slices.Sorted(maps.Keys(r.Servers.Servers)) {
			srv := r.Servers.Servers[name]
			servers = append(servers, object{"name": name, "command": srv.Command, "args": srv.Args, "env": []object{}})
		}
	}
	args := object{"cwd": r.Dir, "mcpServers": servers}
	if r.ResumeID != "" {
		caps := hello.AgentCapabilities.SessionCapabilities
		var capabilities object
		if decode(caps.Resume, &capabilities) != nil {
			return errors.New("agy cannot resume this session; retry with --handoff")
		}
		args["sessionId"] = r.ResumeID
		if err := c.call("session/resume", args, nil); err != nil {
			return err
		}
		out.Session = r.ResumeID
	} else {
		var session struct{ SessionID string }
		if err := c.call("session/new", args, &session); err != nil {
			return err
		}
		if session.SessionID == "" {
			return errors.New("agy did not return a session")
		}
		out.Session = session.SessionID
	}
	if model := agyModelWithEffort(r.Model, r.Effort); model != "" {
		if err := c.call("session/set_model", object{"sessionId": out.Session, "modelId": model}, nil); err != nil {
			return err
		}
	}
	c.notify = func(p packet) error {
		if p.Method != "session/update" {
			return nil
		}
		var m struct {
			SessionID string
			Update    struct {
				acpTool
				Used, Size *int64
			}
		}
		if err := decode(p.Params, &m); err != nil {
			return err
		}
		if m.SessionID != out.Session {
			return nil
		}
		switch m.Update.SessionUpdate {
		case "tool_call", "tool_call_update":
			// Notifications are installed only after model selection, for session/prompt.
			m.Update.record(&out.trace)
		case "agent_thought_chunk":
			var content struct{ Type, Text string }
			if err := decode(m.Update.Content, &content); err != nil {
				return err
			}
			if content.Type == "text" || content.Type == "" {
				h.Think(content.Text)
			}
		case "agent_message_chunk":
			var content struct{ Type, Text string }
			if err := decode(m.Update.Content, &content); err != nil {
				return err
			}
			if content.Type == "text" {
				return appendText(out, h, content.Text)
			}
		case "usage_update":
			out.Usage.Context = m.Update.Used
			out.Usage.Capacity = m.Update.Size
		}
		return nil
	}
	var end struct {
		StopReason string
		Usage      struct {
			TotalTokens, InputTokens, OutputTokens *int64
			CachedReadTokens, CachedWriteTokens    int64
		}
	}
	prompting = true
	if err := c.call("session/prompt", object{"sessionId": out.Session, "prompt": []object{{"type": "text", "text": r.Text()}}}, &end); err != nil {
		return err
	}
	v := end.Usage
	if v.TotalTokens != nil && *v.TotalTokens >= 0 {
		out.Usage.Tokens = v.TotalTokens
		out.Usage.Breakdown = meter.Split(v.InputTokens, v.OutputTokens, v.TotalTokens, v.CachedReadTokens, v.CachedWriteTokens)
	}
	if end.StopReason != "end_turn" {
		return errors.New("agy stopped before end_turn")
	}
	return nil
}
