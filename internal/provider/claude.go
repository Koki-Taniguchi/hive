package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/meter"
)

func claudeTemporaryEnv(env []string) []string {
	return append(env, "CLAUDE_CODE_SKIP_PROMPT_HISTORY=1", "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1")
}

func claudeArgs(r agent.Request) []string {
	mode := r.Permission.Name()
	if r.Plan {
		mode = "plan"
	}
	args := []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--include-partial-messages", "--verbose", "--permission-prompt-tool", "stdio", "--permission-mode", mode, "--thinking-display", "summarized"}
	if r.Plan || r.ReadOnly {
		tools := "Read,Grep,Glob"
		if r.Plan {
			tools += ",AskUserQuestion"
		} else if r.Dir == "" {
			tools = ""
		}
		args = append(args, "--tools", tools, "--strict-mcp-config", "--setting-sources", "", "--settings", `{"disableAllHooks":true}`)
	}
	if r.Ephemeral {
		args = append(args, "--no-session-persistence")
	}
	if r.Servers != nil {
		config, _ := json.Marshal(r.Servers)
		args = append(args, "--mcp-config", string(config))
	}
	if r.ResumeID != "" {
		args = append(args, "--resume", r.ResumeID)
	}
	if r.Model != "" {
		args = append(args, "--model", r.Model)
	}
	if r.Effort != "" {
		args = append(args, "--effort", string(r.Effort))
	}
	return args
}

type claudeEnvelope struct {
	Error                         json.RawMessage
	Type, Subtype, PermissionMode string
	Parent                        string `json:"parent_tool_use_id"`
	Session                       string `json:"session_id"`
	RequestID                     string `json:"request_id"`
	Request                       struct {
		Subtype string
		Tool    string `json:"tool_name"`
		Input   json.RawMessage
	}
	Response struct {
		Subtype   string
		RequestID string          `json:"request_id"`
		Payload   json.RawMessage `json:"response"`
	}
	Message json.RawMessage
	Event   json.RawMessage // other message types use a plain string
	Rate    struct {
		Status         string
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
	Result    string
	IsError   bool   `json:"is_error"`
	APIError  string `json:"api_error"`
	APIStatus *int   `json:"api_error_status"`
}

// unreachable reports that the CLI never got a usable response. The reason is
// the assistant message's error field, which ordinary replies do not have.
func (m claudeEnvelope) unreachable(reason, text string) bool {
	if m.APIStatus != nil {
		return false
	}
	switch m.APIError {
	case "connection_failed", "request_timeout":
		return true
	case "":
		// Some transport codes, such as EPROTO, have no typed kind.
		return reason != "" && strings.HasPrefix(text, "API Error: Unable to connect to API (")
	}
	return false
}

func claudeRun(w Wire, r agent.Request, h agent.Hooks, out *answer) (err error) {
	if err := w.Send(object{"type": "control_request", "request_id": "init", "request": object{"subtype": "initialize", "hooks": nil}}); err != nil {
		return err
	}
	sent := false
	var rejected *agent.LimitWindow
	var assistantError string
	editDiffs := map[string]string{}
	stream := claudeStream{out: out, hooks: h}
	defer func() {
		if err != nil {
			stream.keep()
		}
	}()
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
		case "system":
			if r.Plan && m.Subtype == "init" && m.PermissionMode != "plan" {
				return errors.New("claude did not enter plan mode")
			}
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
				if sent && m.Request.Tool == "AskUserQuestion" {
					body = claudeQuestion(m.Request.Input, h, r.Key)
				} else if sent && m.Request.Tool != "" && decode(m.Request.Input, &input) == nil {
					d := h.Review(agent.Approval{Run: r.Key, Action: "claude " + m.Request.Tool, Details: string(m.Request.Input), Feedback: true})
					if d.Allow {
						body = object{"behavior": "allow", "updatedInput": m.Request.Input}
					} else if d.Message != "" {
						body["message"] = d.Message
					}
				}
				reply = object{"request_id": m.RequestID, "subtype": "success", "response": body}
			}
			if err := w.Send(object{"type": "control_response", "response": reply}); err != nil {
				return err
			}
		case "user":
			if sent && m.Parent == "" {
				claudeResultsWithDiffs(&out.trace, m.Message, editDiffs)
			}
		case "stream_event":
			if sent && m.Parent == "" {
				if err := stream.event(m.Event); err != nil {
					return err
				}
			}
		case "assistant":
			if !sent || m.Parent != "" {
				continue
			}
			var msg struct {
				Model   string
				Content []struct {
					Type, Text, Thinking, Signature, ID, Name string
					Input                                     json.RawMessage
				}
			}
			if err := decode(m.Message, &msg); err != nil {
				return err
			}
			assistantError = ""
			_ = json.Unmarshal(m.Error, &assistantError)
			if assistantError == "rate_limit" || len(msg.Content) > 0 && m.unreachable(assistantError, msg.Content[0].Text) {
				continue
			} // do not replay failure diagnostics as model output
			if assistantError != "" {
				stream.keep() // a diagnostic does not replace partial text
			}
			if msg.Model != "" {
				out.Usage.Model = msg.Model
			}
			for _, chunk := range msg.Content {
				if chunk.Type == "thinking" && chunk.Thinking != "" {
					stream.completeThought(chunk.Thinking, chunk.Signature)
				}
				if chunk.Type == "tool_use" {
					startTool(&out.trace, chunk.ID, chunk.Name, chunk.Input)
					if out.trace.Details && chunk.ID != "" && namedTool(chunk.Name) == activity.Edit {
						if diff := editDiffPreview(chunk.Name, chunk.Input); diff != "" {
							editDiffs[chunk.ID] = diff
						}
					}
				}
				if chunk.Type == "text" {
					if err := stream.complete(chunk.Text); err != nil {
						return err
					}
				}
			}
		case "rate_limit_event":
			m.mergeQuota(&out.Usage)
			if sent && m.Parent == "" {
				switch m.Rate.Status {
				case "rejected":
					rejected = &agent.LimitWindow{Name: m.Rate.RateLimitType, ResetsAt: resetAt(m.Rate.ResetsAt)}
				case "allowed", "allowed_warning":
					rejected = nil
				}
			}
		case "result":
			if !sent {
				return errors.New("claude completed before submission")
			}
			if m.Usage.Input != nil && m.Usage.Output != nil {
				v := meter.Tokens{Input: *m.Usage.Input, Output: *m.Usage.Output, Read: m.Usage.Read, Write: m.Usage.Creation}
				if total := v.Total(); total != nil {
					out.Usage.Tokens = total
					out.Usage.Breakdown = &v
				}
			}
			if m.IsError || m.Subtype != "success" {
				if assistantError == "rate_limit" || assistantError == "" && rejected != nil {
					return out.limited(agent.RateLimit, rejected)
				}
				if m.unreachable(assistantError, m.Result) {
					return fmt.Errorf("claude: %w", agent.ErrConnectionLost)
				}
				if m.APIStatus == nil && (m.APIError == "tls_untrusted_ca" || m.APIError == "tls_cert_invalid") {
					return errors.New("claude: the API server's TLS certificate is not trusted; check the proxy and CA settings")
				}
				return errors.New("claude turn failed; check login and limits")
			}
			if err := stream.finish(m.Result); err != nil {
				return err
			}
			out.final(m.Result)
			return nil
		}
	}
}
func (m claudeEnvelope) mergeQuota(u *agent.Usage) {
	if m.Rate.Utilization != nil {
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
}
