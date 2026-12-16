package provider

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"hive/internal/agent"
)

func claudeArgs(r agent.Request) []string {
	args := []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--permission-prompt-tool", "stdio", "--permission-mode", "default"}
	if r.ResumeID != "" {
		args = append(args, "--resume", r.ResumeID)
	}
	if r.Model != "" {
		args = append(args, "--model", r.Model)
	}
	return args
}

type claudeEnvelope struct {
	Type, Subtype string
	Session       string `json:"session_id"`
	RequestID     string `json:"request_id"`
	Request       struct {
		Subtype string
		Tool    string `json:"tool_name"`
		Input   json.RawMessage
	}
	Response struct {
		Subtype   string
		RequestID string `json:"request_id"`
	}
	Message json.RawMessage
	Rate    struct {
		RateLimitType  string
		Utilization    *float64
		ResetsAt       *int64
		UnifiedWindows map[string]struct {
			Utilization *float64
			ResetsAt    *int64
		}
	} `json:"rate_limit_info"`
	Usage struct {
		Input    *int64 `json:"input_tokens"`
		Output   *int64 `json:"output_tokens"`
		Read     int64  `json:"cache_read_input_tokens"`
		Creation int64  `json:"cache_creation_input_tokens"`
	}
	Result  string
	IsError bool `json:"is_error"`
}

func claudeRun(w Wire, r agent.Request, h agent.Hooks, out *answer) error {
	if err := w.Send(object{"type": "control_request", "request_id": "init", "request": object{"subtype": "initialize", "hooks": nil}}); err != nil {
		return err
	}
	sent := false
	for {
		var m claudeEnvelope
		if err := w.Receive(&m); err != nil {
			return err
		}
		if m.Session != "" {
			if (r.ResumeID != "" && m.Session != r.ResumeID) || (out.Session != "" && out.Session != m.Session) {
				return errors.New("claude changed session unexpectedly")
			}
			out.Session = m.Session
		}
		switch m.Type {
		case "control_response":
			if sent || m.Response.RequestID != "init" {
				continue
			}
			if m.Response.Subtype != "success" {
				return errors.New("claude initialization failed")
			}
			if err := w.Send(object{"type": "user", "message": object{"role": "user", "content": r.Text()}}); err != nil {
				return err
			}
			sent = true
		case "control_request":
			if m.RequestID == "" {
				return errors.New("claude request ID missing")
			}
			reply := object{"request_id": m.RequestID, "subtype": "error", "error": "unsupported client request"}
			if m.Request.Subtype == "can_use_tool" {
				body := object{"behavior": "deny", "message": "not approved by user"}
				var input object
				if sent && m.Request.Tool != "" && decode(m.Request.Input, &input) == nil && h.Ask(r.Key, "claude "+m.Request.Tool, string(m.Request.Input)) {
					body = object{"behavior": "allow", "updatedInput": m.Request.Input}
				}
				reply = object{"request_id": m.RequestID, "subtype": "success", "response": body}
			}
			if err := w.Send(object{"type": "control_response", "response": reply}); err != nil {
				return err
			}
		case "assistant":
			if !sent {
				continue
			}
			var msg struct{ Content []struct{ Type, Text string } }
			if err := decode(m.Message, &msg); err != nil {
				return err
			}
			for _, chunk := range msg.Content {
				if chunk.Type == "text" {
					if err := appendText(out, h, chunk.Text); err != nil {
						return err
					}
				}
			}
		case "rate_limit_event":
			u := &out.Usage
			if m.Rate.Utilization != nil && m.Rate.RateLimitType != "" {
				addQuota(u, m.Rate.RateLimitType, *m.Rate.Utilization*100, m.Rate.ResetsAt)
			}
			names := make([]string, 0, len(m.Rate.UnifiedWindows))
			for name := range m.Rate.UnifiedWindows {
				names = append(names, name)
			}
			slices.Sort(names)
			for _, name := range names {
				v := m.Rate.UnifiedWindows[name]
				if v.Utilization != nil {
					addQuota(u, name, *v.Utilization*100, v.ResetsAt)
				}
			}
		case "result":
			if !sent {
				return errors.New("claude completed before submission")
			}
			if m.Usage.Input != nil && m.Usage.Output != nil {
				total := *m.Usage.Input + *m.Usage.Output + m.Usage.Read + m.Usage.Creation
				out.Usage.Tokens = &total
			}
			if m.IsError || m.Subtype != "success" {
				return errors.New("claude turn failed; check login and limits")
			}
			if out.body.Len() == 0 && strings.TrimSpace(m.Result) != "" {
				return appendText(out, h, m.Result)
			}
			return nil
		}
	}
}
