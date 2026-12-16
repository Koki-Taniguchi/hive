package provider

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"

	"hive/internal/agent"
)

// Without the Pi permission hook, RPC alone cannot enforce Supervised.
// Expose chat only, including when a project is already trusted.
func piArgs(r agent.Request) []string {
	args := []string{"--mode", "rpc", "--no-tools", "--no-extensions", "--no-mcp", "--no-approve", "--no-skills", "--no-prompt-templates"}
	if r.ResumeID != "" {
		args = append(args, "--session", r.ResumeID)
	}
	if r.Model != "" {
		args = append(args, "--model", r.Model)
	}
	return args
}

type piPacket struct {
	Type, ID, Command, Method string
	Success, Aborted          bool
	Data                      struct {
		SessionFile, Disposition string
		Model                    struct{ ContextWindow *int64 }
	}
	AssistantMessageEvent struct{ Type, Delta string }
	Message               struct {
		Role, StopReason string
		Content          json.RawMessage
		Usage            struct{ TotalTokens *int64 }
	}
}

func piRun(w Wire, r agent.Request, h agent.Hooks, out *answer) error {
	if err := w.Send(object{"id": "state", "type": "get_state"}); err != nil {
		return err
	}
	sent, accepted, settled := false, false, false
	var failed bool
	var start int
	for !accepted || !settled {
		var m piPacket
		if err := w.Receive(&m); err != nil {
			return err
		}
		switch m.Type {
		case "response":
			switch m.ID {
			case "state":
				if sent || !m.Success {
					return errors.New("pi get_state failed")
				}
				if filepath.IsAbs(m.Data.SessionFile) {
					out.Session = m.Data.SessionFile
				}
				if r.ResumeID != "" && out.Session != r.ResumeID {
					return errors.New("pi session mismatch")
				}
				if cap := m.Data.Model.ContextWindow; cap != nil && *cap > 0 {
					out.Usage.Capacity = cap
				}
				if err := w.Send(object{"type": "prompt", "id": "turn", "message": r.Text()}); err != nil {
					return err
				}
				sent = true
			case "turn":
				if !sent || !m.Success {
					return errors.New("pi rejected prompt; check login and model")
				}
				if m.Data.Disposition == "handled" {
					return errors.New("pi handled a command instead of starting a turn")
				}
				accepted = true
			}
		case "extension_ui_request":
			switch m.Method {
			case "select", "confirm", "input", "editor":
				if err := w.Send(object{"type": "extension_ui_response", "id": m.ID, "cancelled": true}); err != nil {
					return err
				}
			}
		case "message_start":
			if m.Message.Role == "assistant" {
				start = out.body.Len()
			}
		case "message_update":
			if sent && m.AssistantMessageEvent.Type == "text_delta" {
				if err := appendText(out, h, m.AssistantMessageEvent.Delta); err != nil {
					return err
				}
			}
		case "message_end":
			if !sent || m.Message.Role != "assistant" {
				continue
			}
			failed = m.Message.StopReason == "error" || m.Message.StopReason == "aborted"
			var blocks []struct{ Type, Text string }
			if m.Message.Content != nil {
				if err := decode(m.Message.Content, &blocks); err != nil {
					return err
				}
				var final strings.Builder
				for _, part := range blocks {
					if part.Type == "text" {
						final.WriteString(part.Text)
					}
				}
				if start+final.Len() > maxReply {
					return errors.New("pi reply too large")
				}
				if out.body.Len() == start {
					h.Write(final.String())
				}
				out.body.Truncate(start)
				out.body.WriteString(final.String())
				start = out.body.Len()
			}
			if n := m.Message.Usage.TotalTokens; n != nil {
				if out.Usage.Tokens == nil {
					out.Usage.Tokens = new(int64)
				}
				*out.Usage.Tokens += *n
			}
		case "agent_settled":
			if !sent {
				continue
			}
			if m.Aborted || failed {
				return errors.New("pi turn aborted or failed")
			}
			settled = true
		}
	}
	return nil
}
