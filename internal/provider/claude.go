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
	args := []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--include-partial-messages", "--verbose", "--permission-prompt-tool", "stdio", "--permission-mode", mode, "--thinking-display", "summarized",
		// MCP servers and skills come from hive, never from the user's Claude settings.
		"--strict-mcp-config", "--disable-slash-commands"}
	settings := object{}
	if len(r.Connectors) > 0 {
		// The strict flag would also turn off the connectors of claude.ai.
		args = slices.DeleteFunc(args, func(arg string) bool { return arg == "--strict-mcp-config" })
		settings["allowedMcpServers"] = claudeServerRules(r)
	}
	if r.Plan || r.ReadOnly {
		tools := "Read,Grep,Glob"
		if r.Plan {
			tools += ",AskUserQuestion"
		} else if r.Dir == "" {
			tools = ""
		}
		args = append(args, "--tools", tools, "--setting-sources", "")
		settings["disableAllHooks"] = true
	}
	rules := object{}
	if allow := claudeSkillRules(r.SkillDirs); len(allow) > 0 {
		rules["allow"] = allow
	}
	if len(r.Connectors) > 0 {
		// This rule also holds when the user skips all other prompts.
		rules["ask"] = []string{claudeConnectorTool + "*"}
	}
	if len(rules) > 0 {
		settings["permissions"] = rules
	}
	if len(settings) > 0 {
		data, _ := json.Marshal(settings)
		args = append(args, "--settings", string(data))
	}
	if r.Ephemeral {
		args = append(args, "--no-session-persistence")
	}
	if r.Servers != nil {
		servers := object{}
		for name, srv := range r.Servers.Servers {
			entry := object{"command": srv.Command, "args": srv.Args}
			if name == "hive" {
				// Otherwise the model has to search for each tool before a call.
				entry["alwaysLoad"] = true
			}
			servers[name] = entry
		}
		config, _ := json.Marshal(object{"mcpServers": servers})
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

// Claude asks before it reads outside the workspace. The skills that hive
// listed are the exception. Names that would change the rule keep the prompt.
func claudeSkillRules(dirs []string) []string {
	var rules []string
	for _, dir := range dirs {
		if strings.HasPrefix(dir, "/") && !strings.ContainsAny(dir, `()[]{}*?!\`) {
			rules = append(rules, "Read(/"+dir+"/**)")
		}
	}
	return rules
}

type claudeEnvelope struct {
	Error                         json.RawMessage
	Type, Subtype, PermissionMode string
	UUID                          string
	Parent                        string `json:"parent_tool_use_id"`
	Session                       string `json:"session_id"`
	RequestID                     string `json:"request_id"`
	Request                       struct {
		Subtype string
		Tool    string `json:"tool_name"`
		Input   json.RawMessage
		Reason  string `json:"decision_reason"`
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

func claudeRun(w Wire, r agent.Request, h agent.Hooks, out *answer) error {
	ready, err := openClaude(w, r, h, out)
	if err != nil {
		return err
	}
	return ready.run(r, h, out)
}

type claudeTurn struct {
	w              Wire
	req            agent.Request
	hooks          agent.Hooks
	out            *answer
	stream         claudeStream
	ready, sent    bool
	rejected       *agent.LimitWindow
	assistantError string
	editDiffs      map[string]string
	servers        json.RawMessage // the last answer to mcp_status
	readOnly       map[string]bool // connector tools that change nothing
	nested         map[string]bool // tool calls of built-in subagents
}

// openClaude waits for the handshake. With the hive tools, Claude then connects
// to every MCP server of the user before it handles the first message.
func openClaude(w Wire, r agent.Request, h agent.Hooks, out *answer) (opened, error) {
	t := &claudeTurn{w: w, req: r, hooks: h, out: out, editDiffs: map[string]string{}}
	if err := w.Send(object{"type": "control_request", "request_id": "init", "request": object{"subtype": "initialize", "hooks": nil}}); err != nil {
		return opened{}, err
	}
	for !t.ready {
		if _, err := t.next(); err != nil {
			return opened{}, err
		}
	}
	if len(r.Connectors) > 0 {
		if err := t.awaitConnectors(); err != nil {
			return opened{}, err
		}
	}
	return opened{
		read: func() error { _, err := t.next(); return err },
		run: func(r agent.Request, h agent.Hooks, now *answer) error {
			if now != out {
				now.Session, now.Usage = out.Session, out.Usage
			}
			t.req, t.hooks, t.out = r, h, now
			return t.run()
		},
	}, nil
}

func (t *claudeTurn) run() (err error) {
	t.stream = claudeStream{out: t.out, hooks: t.hooks}
	defer func() {
		if err != nil {
			t.stream.keep()
		}
	}()
	if err := t.w.Send(object{"type": "user", "message": object{"role": "user", "content": t.req.Text()}}); err != nil {
		return err
	}
	t.sent = true
	for {
		if done, err := t.next(); done || err != nil {
			return err
		}
	}
}

// nestedResults keeps the results of calls that a subagent started, so that a
// subagent cannot end a call of its parent.
func (t *claudeTurn) nestedResults(message json.RawMessage) json.RawMessage {
	var m struct{ Content []json.RawMessage }
	_ = json.Unmarshal(message, &m)
	m.Content = slices.DeleteFunc(m.Content, func(raw json.RawMessage) bool {
		var v struct {
			ID string `json:"tool_use_id"`
		}
		return json.Unmarshal(raw, &v) != nil || !t.nested[v.ID]
	})
	data, _ := json.Marshal(object{"content": m.Content})
	return data
}

func claudeAsksItself(r agent.Request, tool string) bool {
	parts := strings.Split(tool, "__")
	return len(parts) == 3 && parts[0] == "mcp" && asksItself(r, parts[1], parts[2])
}

// next handles one message and reports whether the turn is complete.
func (t *claudeTurn) next() (done bool, err error) {
	w, r, h, out := t.w, t.req, t.hooks, t.out
	var m claudeEnvelope
	if err := w.Receive(&m); err != nil {
		return false, err
	}
	if m.Session != "" {
		if (r.ResumeID != "" && m.Session != r.ResumeID) || (out.Session != "" && out.Session != m.Session) {
			return false, errors.New("claude changed session unexpectedly")
		}
		out.Session = m.Session
	}
	switch m.Type {
	case "system":
		if r.Plan && m.Subtype == "init" && m.PermissionMode != "plan" {
			return false, errors.New("claude did not enter plan mode")
		}
		if t.sent && m.Subtype == "compact_boundary" {
			out.trace.EndNamed("compact-"+m.UUID, activity.Other, "ContextCompaction", activity.Completed, nil, "", "")
		}
	case "control_response":
		if m.Response.RequestID == claudeStatusID {
			if m.Response.Subtype != "success" || m.Response.Payload == nil {
				return false, errors.New("claude did not report its MCP servers")
			}
			t.servers = m.Response.Payload
			return false, nil
		}
		if t.ready || m.Response.RequestID != "init" {
			return false, nil
		}
		if m.Response.Subtype != "success" {
			return false, errors.New("claude initialization failed")
		}
		t.ready = true
	case "control_request":
		if m.RequestID == "" {
			return false, errors.New("claude request ID missing")
		}
		reply := object{"request_id": m.RequestID, "subtype": "error", "error": "unsupported client request"}
		if m.Request.Subtype == "can_use_tool" {
			body := object{"behavior": "deny", "message": "not approved by user"}
			var input object
			live := t.sent && !out.stopped()
			if live && m.Request.Tool == "AskUserQuestion" {
				body = claudeQuestion(m.Request.Input, h, r.Key)
			} else if live && (t.readOnly[m.Request.Tool] || claudeAsksItself(r, m.Request.Tool)) {
				body = object{"behavior": "allow", "updatedInput": m.Request.Input}
			} else if live && m.Request.Tool != "" && decode(m.Request.Input, &input) == nil {
				d := h.Review(agent.Approval{Run: r.Key, Action: "claude " + m.Request.Tool, Details: string(m.Request.Input), Reason: m.Request.Reason, Feedback: true})
				if d.Allow {
					body = object{"behavior": "allow", "updatedInput": m.Request.Input}
				} else if d.Message != "" {
					body["message"] = d.Message
				}
			}
			reply = object{"request_id": m.RequestID, "subtype": "success", "response": body}
		}
		if err := w.Send(object{"type": "control_response", "response": reply}); err != nil {
			return false, err
		}
	case "user":
		if t.sent && m.Parent == "" {
			claudeResultsWithDiffs(&out.trace, m.Message, t.editDiffs)
		} else if t.sent {
			claudeResultsWithDiffs(&out.trace, t.nestedResults(m.Message), nil)
		}
	case "stream_event":
		if t.sent && m.Parent == "" {
			if err := t.stream.event(m.Event); err != nil {
				return false, err
			}
		}
	case "assistant":
		if !t.sent {
			return false, nil
		}
		var msg struct {
			Model   string
			Content []struct {
				Type, Text, Thinking, Signature, ID, Name string
				Input                                     json.RawMessage
			}
		}
		if err := decode(m.Message, &msg); err != nil {
			return false, err
		}
		if m.Parent != "" {
			// Only the tools of a built-in subagent are shown. Its text belongs
			// to the agent that started it.
			for _, chunk := range msg.Content {
				if chunk.Type == "tool_use" {
					if t.nested == nil {
						t.nested = map[string]bool{}
					}
					t.nested[chunk.ID] = true
					startTool(&out.trace, chunk.ID, chunk.Name, chunk.Input)
				}
			}
			return false, nil
		}
		t.assistantError = ""
		_ = json.Unmarshal(m.Error, &t.assistantError)
		if t.assistantError == "rate_limit" || len(msg.Content) > 0 && m.unreachable(t.assistantError, msg.Content[0].Text) {
			return false, nil
		} // do not replay failure diagnostics as model output
		if t.assistantError != "" {
			t.stream.keep() // a diagnostic does not replace partial text
		}
		if msg.Model != "" && msg.Model != "<synthetic>" { // the CLI wrote the message itself
			out.Usage.Model = msg.Model
		}
		for _, chunk := range msg.Content {
			if chunk.Type == "thinking" && chunk.Thinking != "" {
				t.stream.completeThought(chunk.Thinking, chunk.Signature)
			}
			if chunk.Type == "tool_use" {
				startTool(&out.trace, chunk.ID, chunk.Name, chunk.Input)
				if out.trace.Details && chunk.ID != "" && namedTool(chunk.Name) == activity.Edit {
					if diff := editDiffPreview(chunk.Name, chunk.Input); diff != "" {
						t.editDiffs[chunk.ID] = diff
					}
				}
			}
			if chunk.Type == "text" {
				if err := t.stream.complete(chunk.Text); err != nil {
					return false, err
				}
			}
		}
	case "rate_limit_event":
		m.mergeQuota(&out.Usage)
		if t.sent && m.Parent == "" {
			switch m.Rate.Status {
			case "rejected":
				t.rejected = &agent.LimitWindow{Name: m.Rate.RateLimitType, ResetsAt: resetAt(m.Rate.ResetsAt)}
			case "allowed", "allowed_warning":
				t.rejected = nil
			}
		}
	case "result":
		if !t.sent {
			return false, errors.New("claude completed before submission")
		}
		if m.Usage.Input != nil && m.Usage.Output != nil {
			v := meter.Tokens{Input: *m.Usage.Input, Output: *m.Usage.Output, Read: m.Usage.Read, Write: m.Usage.Creation}
			if total := v.Total(); total != nil {
				out.Usage.Tokens = total
				out.Usage.Breakdown = &v
			}
		}
		if m.IsError || m.Subtype != "success" {
			if t.assistantError == "rate_limit" || t.assistantError == "" && t.rejected != nil {
				return false, out.limited(agent.RateLimit, t.rejected)
			}
			if m.unreachable(t.assistantError, m.Result) {
				return false, fmt.Errorf("claude: %w", agent.ErrConnectionLost)
			}
			if m.APIStatus == nil && (m.APIError == "tls_untrusted_ca" || m.APIError == "tls_cert_invalid") {
				return false, errors.New("claude: the API server's TLS certificate is not trusted; check the proxy and CA settings")
			}
			return false, errors.New("claude turn failed; check login and limits")
		}
		if err := t.stream.finish(m.Result); err != nil {
			return false, err
		}
		out.final(m.Result)
		return true, nil
	}
	return false, nil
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
