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

func agyArgs(r agent.Request) []string {
	if r.Permission == policy.Bypass {
		return []string{"acp", "--dangerously-skip-permissions"}
	}
	return []string{"acp"}
}

func agyRun(w Wire, r agent.Request, h agent.Hooks, out *answer) error {
	ready, err := openAgy(w, r, h, out)
	if err != nil {
		return err
	}
	return ready.run(r, h, out)
}

// openAgy signs in, loads the models and creates the session.
func openAgy(w Wire, r agent.Request, h agent.Hooks, out *answer) (opened, error) {
	c := &rpc{w: w, versioned: true}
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
		return opened{}, err
	}
	if hello.ProtocolVersion != 1 {
		return opened{}, errors.New("unsupported ACP version")
	}
	servers := []object{}
	if r.Servers != nil {
		for _, name := range slices.Sorted(maps.Keys(r.Servers.Servers)) {
			srv := r.Servers.Servers[name]
			servers = append(servers, object{"name": name, "command": srv.Command, "args": srv.Args, "env": []object{}})
		}
	}
	args := object{"cwd": r.Dir, "mcpServers": servers}
	if r.Servers != nil {
		// By default the model has to read a file with the definition of each
		// MCP tool before it can call it.
		args["_meta"] = object{"antigravity": object{"eagerMcpServers": []string{"hive"}}}
	}
	var session agySession
	if r.ResumeID != "" {
		caps := hello.AgentCapabilities.SessionCapabilities
		var capabilities object
		if decode(caps.Resume, &capabilities) != nil {
			return opened{}, errors.New("agy cannot resume this session; retry with --handoff")
		}
		args["sessionId"] = r.ResumeID
		if err := c.call("session/resume", args, &session); err != nil {
			return opened{}, err
		}
		out.Session = r.ResumeID
	} else {
		if err := c.call("session/new", args, &session); err != nil {
			return opened{}, err
		}
		if session.SessionID == "" {
			return opened{}, errors.New("agy did not return a session")
		}
		out.Session = session.SessionID
	}
	resolvedModel, err := session.configure(c, out.Session, r.Model, r.Effort)
	if _, missing := errors.AsType[agyNoLevel](err); missing && r.Quick {
		resolvedModel, err = session.configure(c, out.Session, r.Model, "")
	}
	if err != nil {
		return opened{}, err
	}
	out.Usage.Model = resolvedModel
	return opened{
		read: func() error { _, err := c.read(); return err },
		run: func(now agent.Request, hooks agent.Hooks, result *answer) error {
			if result != out {
				result.Session, result.Usage = out.Session, out.Usage
			}
			r, h, out, prompting = now, hooks, result, true
			return agyPrompt(c, r, h, out)
		},
	}, nil
}

func agyPrompt(c *rpc, r agent.Request, h agent.Hooks, out *answer) error {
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
	// Antigravity ACP surfaces quota-pool denials as a single banner with no
	// tool calls and zero billed tokens while still returning end_turn.
	if kind := agyZeroWorkQuotaLimit(out); kind != "" {
		out.body.Reset()
		return out.limited(kind, nil)
	}
	return nil
}

func agyZeroWorkQuotaLimit(out *answer) agent.LimitKind {
	if out.Usage.Tokens != nil && *out.Usage.Tokens > 0 {
		return ""
	}
	if out.Usage.Context != nil && *out.Usage.Context > 0 {
		return ""
	}
	if out.trace.HasItems() {
		return ""
	}
	text := strings.TrimSpace(out.body.String())
	if text == "" || len(text) > 512 {
		return ""
	}
	low := strings.ToLower(text)
	switch {
	case strings.Contains(low, "quota pool exhausted"),
		strings.Contains(low, "quota exhausted"),
		strings.Contains(low, "usage limit reached"):
		return agent.UsageLimit
	case strings.Contains(low, "rate limit exceeded"),
		strings.Contains(low, "too many requests"):
		return agent.RateLimit
	default:
		return ""
	}
}
