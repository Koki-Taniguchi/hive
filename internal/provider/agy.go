package provider

import (
	"encoding/json"
	"errors"

	"hive/internal/agent"
)

func agyArgs(agent.Request) []string { return []string{"acp"} }

func agyRun(w Wire, r agent.Request, h agent.Hooks, out *answer) error {
	c := rpc{w: w, versioned: true}
	prompting := false
	c.request = func(p packet) (any, bool) {
		if p.Method != "session/request_permission" {
			return nil, false
		}
		var a struct {
			SessionID string
			ToolCall  struct {
				Title    string
				RawInput json.RawMessage
			}
			Options []struct{ OptionID, Kind string }
		}
		cancel := object{"outcome": object{"outcome": "cancelled"}}
		if !prompting || decode(p.Params, &a) != nil || out.Session == "" || a.SessionID != out.Session {
			return cancel, true
		}
		var allow, reject string
		for _, o := range a.Options {
			switch o.Kind {
			case "allow_once":
				allow = o.OptionID
			case "reject_once":
				reject = o.OptionID
			}
		}
		chosen := reject
		if allow != "" && a.ToolCall.Title != "" && h.Ask(r.Key, "agy "+a.ToolCall.Title, string(a.ToolCall.RawInput)) {
			chosen = allow
		}
		if chosen == "" {
			return cancel, true
		}
		return object{"outcome": object{"outcome": "selected", "optionId": chosen}}, true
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
	args := object{"cwd": r.Dir, "mcpServers": []object{}}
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
	if r.Model != "" {
		if err := c.call("session/set_model", object{"sessionId": out.Session, "modelId": r.Model}, nil); err != nil {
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
				SessionUpdate string
				Content       json.RawMessage
				Used, Size    *int64
			}
		}
		if err := decode(p.Params, &m); err != nil {
			return err
		}
		if m.SessionID != out.Session {
			return nil
		}
		switch m.Update.SessionUpdate {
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
		Usage      struct{ TotalTokens *int64 }
	}
	prompting = true
	if err := c.call("session/prompt", object{"sessionId": out.Session, "prompt": []object{{"type": "text", "text": r.Text()}}}, &end); err != nil {
		return err
	}
	out.Usage.Tokens = end.Usage.TotalTokens
	if end.StopReason != "end_turn" {
		return errors.New("agy stopped before end_turn")
	}
	return nil
}
