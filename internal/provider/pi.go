package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/meter"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

// Without the Pi permission hook, RPC alone cannot enforce Supervised.
// The safe default therefore disables built-ins, even in a trusted project.
func piArgs(r agent.Request) []string {
	args := []string{"--mode", "rpc", "--no-tools", "--no-extensions", "--no-mcp", "--no-approve", "--no-skills", "--no-prompt-templates"}
	if r.Servers != nil {
		var allow []string
		if r.Permission == policy.Bypass {
			allow = []string{"read", "bash", "edit", "write", "grep", "find", "ls"}
		}
		for _, name := range slices.Sorted(maps.Keys(r.Servers.Servers)) {
			allow = append(allow, "mcp__"+name+"__*")
		}
		args = []string{"--mode", "rpc", "--no-builtin-tools", "--no-extensions", "--no-approve", "--no-skills", "--no-prompt-templates", "--agent-dir", r.Servers.PiDir}
		if !r.Ephemeral {
			args = append(args, "--session-dir", r.Servers.SessionDir)
		}
		args = append(args, "--tools", strings.Join(allow, ","))
	}
	if r.Permission == policy.Bypass {
		args = slices.DeleteFunc(args, func(arg string) bool { return arg == "--no-tools" || arg == "--no-builtin-tools" })
	}
	if r.Ephemeral {
		args = append(args, "--no-session")
	}
	if r.ResumeID != "" {
		args = append(args, "--session", r.ResumeID)
	}
	if r.Model != "" {
		args = append(args, "--model", r.Model)
	}
	if r.Effort != "" {
		args = append(args, "--thinking", string(r.Effort))
	}
	return args
}

type piPacket struct {
	Error                     json.RawMessage
	ToolCallID, ToolName      string
	Args, Result              json.RawMessage
	IsError                   *bool
	Type, ID, Command, Method string
	Success, Aborted          bool
	Data                      struct {
		SessionID, SessionFile, Disposition string
		MessageCount, PendingMessageCount   *int
		IsStreaming                         bool
		Model                               struct {
			Provider      string
			ID            string
			ContextWindow *int64
		}
	}
	AssistantMessageEvent struct{ Type, Delta string }
	Message               struct {
		Role, StopReason string
		ErrorMessage     json.RawMessage
		Content          json.RawMessage
		Usage            struct {
			TotalTokens, Input, Output *int64
			CacheRead, CacheWrite      int64
		}
	}
}

// A missing response body must never be mistaken for a state that omits
// sessionFile. Check identity and counters before releasing any context.
func (m piPacket) acceptsState(ephemeral bool) bool {
	if !ephemeral {
		return m.Command == "" || m.Command == "get_state"
	}
	d := m.Data
	return m.Command == "get_state" && strings.TrimSpace(d.SessionID) != "" && d.SessionFile == "" &&
		d.MessageCount != nil && *d.MessageCount == 0 && d.PendingMessageCount != nil && *d.PendingMessageCount == 0 && !d.IsStreaming
}

func piRun(w Wire, r agent.Request, h agent.Hooks, out *answer) error {
	if err := w.Send(object{"id": "state", "type": "get_state"}); err != nil {
		return err
	}
	sent, accepted, settled := false, false, false
	control := steering{wire: w, message: func(id, text string) object {
		return object{"type": "steer", "id": id, "message": text}
	}}
	defer control.close()
	var failed, incomplete, limited, lost bool
	var start int
	var partial string // streamed before the connection was lost
	editDiffs := map[string]string{}
	for !accepted || !settled {
		var m piPacket
		if err := w.Receive(&m); err != nil {
			return err
		}
		// Completion and the prompt acknowledgement can arrive in either
		// order. Once settled, only protocol replies and UI cancellation
		// are still relevant. The answer and its usage are already final.
		if settled && m.Type != "response" && m.Type != "extension_ui_request" {
			continue
		}
		switch m.Type {
		case "response":
			switch m.ID {
			case "state":
				if sent || !m.Success {
					return errors.New("pi get_state failed")
				}
				if !m.acceptsState(r.Ephemeral) {
					return errors.New("pi did not confirm the requested session state, refusing to send")
				}
				if filepath.IsAbs(m.Data.SessionFile) {
					out.Session = m.Data.SessionFile
				}
				if r.ResumeID != "" && out.Session != r.ResumeID {
					return errors.New("pi session mismatch")
				}
				out.Usage.Model = m.Data.Model.ID
				if m.Data.Model.Provider != "" && m.Data.Model.ID != "" && !strings.Contains(m.Data.Model.ID, "/") {
					out.Usage.Model = m.Data.Model.Provider + "/" + m.Data.Model.ID
				}
				if cap := m.Data.Model.ContextWindow; cap != nil && *cap > 0 {
					out.Usage.Capacity = cap
				}
				if err := w.Send(object{"type": "prompt", "id": "turn", "message": r.Text()}); err != nil {
					return err
				}
				sent = true
			case "turn":
				if m.Command != "" && m.Command != "prompt" {
					return errors.New("pi returned a response for a different command")
				}
				if sent && !m.Success && http429(m.Error) {
					return out.limited(agent.RateLimit, nil)
				}
				if !sent || !m.Success {
					return errors.New("pi rejected prompt; check login and model")
				}
				if m.Data.Disposition == "handled" {
					return errors.New("pi handled a command instead of starting a turn")
				}
				if !accepted && !settled {
					control.publish(h)
				}
				accepted = true
			default:
				control.piReply(m)
			}
		case "tool_execution_start", "tool_execution_end":
			if sent && !settled {
				m.toolEventWithDiffs(&out.trace, editDiffs)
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
			if sent && m.AssistantMessageEvent.Type == "thinking_delta" {
				h.Think(m.AssistantMessageEvent.Delta)
			}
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
			limited = m.Message.StopReason == "error" && http429(m.Message.ErrorMessage)
			lost = m.Message.StopReason == "error" && piLost(m.Message.ErrorMessage)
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
				partial = ""
				if lost && final.Len() == 0 {
					partial = string(out.body.Bytes()[start:])
				}
				out.body.Truncate(start)
				out.body.WriteString(final.String())
				out.FinalOffset = 0
				if m.Message.StopReason == "stop" {
					out.final(final.String())
				}
				start = out.body.Len()
			}
			v := m.Message.Usage
			if !incomplete {
				if n := v.TotalTokens; n == nil || *n < 0 || out.Usage.Tokens != nil && *n > math.MaxInt64-*out.Usage.Tokens {
					incomplete = true
					out.Usage.Tokens, out.Usage.Breakdown = nil, nil
				} else {
					parts := meter.Split(v.Input, v.Output, n, v.CacheRead, v.CacheWrite)
					if out.Usage.Tokens == nil {
						out.Usage.Tokens, out.Usage.Breakdown = n, parts
					} else {
						*out.Usage.Tokens += *n
						out.Usage.Breakdown = meter.Add(out.Usage.Breakdown, parts)
					}
				}
			}
		case "agent_settled":
			if !sent {
				continue
			}
			if limited && !m.Aborted {
				return out.limited(agent.RateLimit, nil)
			}
			if lost && !m.Aborted {
				out.body.WriteString(partial)
				return fmt.Errorf("pi: %w", agent.ErrConnectionLost)
			}
			if m.Aborted || failed {
				return errors.New("pi turn aborted or failed")
			}
			settled = true
		}
	}
	return nil
}
