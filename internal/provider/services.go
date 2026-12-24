package provider

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

const (
	serviceTimeout  = 2 * time.Minute
	maxServiceTools = 1024
	// The model only triggers the call. Hive supplies the arguments and takes
	// the result from the tool itself, so the smallest model is enough.
	serviceModel = "haiku"
)

var errServiceTools = errors.New("unexpected tool list from the service")

type serviceSession interface {
	tools() ([]agent.ServiceTool, error)
	describe(tool string) (agent.ServiceTool, error)
	call(tool string, args json.RawMessage) (agent.ServiceReply, error)
}

// withService opens a CLI that has this one connector and nothing else.
func (a adapter) withService(ctx context.Context, c agent.Connector, use func(serviceSession) error) error {
	cfg, err := a.probeLaunch()
	if err != nil {
		return err
	}
	r := agent.Request{Ephemeral: true, Dir: cfg.Dir, Connectors: []agent.Connector{c}}
	open := openCodexService
	if a.binary == "claude" {
		open = openClaudeService
		r.Model = serviceModel
		cfg.Args = append(claudeArgs(r), "--tools", "", "--setting-sources", "", "--system-prompt", "You operate one tool for a program. Do exactly what the message asks and nothing else.")
		cfg.Env = append(claudeTemporaryEnv(slices.Clone(a.env)), "MAX_THINKING_TOKENS=0")
	} else {
		cfg.Args = codexArgs(r)
	}
	return a.transport.Exchange(ctx, cfg, func(w Wire) error {
		s, err := open(w, r)
		if err != nil {
			return err
		}
		return use(s)
	})
}

func (a adapter) readServiceTools(ctx context.Context, c agent.Connector, tool string) ([]agent.ServiceTool, error) {
	ctx, cancel := context.WithTimeout(ctx, serviceTimeout)
	defer cancel()
	var out []agent.ServiceTool
	err := a.withService(ctx, c, func(s serviceSession) error {
		list, err := s.tools()
		if err != nil || tool == "" {
			out = list
			return err
		}
		if _, err := findTool(list, tool); err != nil {
			return err
		}
		one, err := s.describe(tool)
		out = []agent.ServiceTool{one}
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (a adapter) callService(ctx context.Context, c agent.Connector, tool string, args json.RawMessage, confirm func() bool) (agent.ServiceReply, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// The time that the user takes to answer does not count.
	limit := time.AfterFunc(serviceTimeout, cancel)
	defer limit.Stop()
	var reply agent.ServiceReply
	sent := false
	err := a.withService(ctx, c, func(s serviceSession) error {
		list, err := s.tools()
		if err != nil {
			return err
		}
		t, err := findTool(list, tool)
		if err != nil {
			return err
		}
		if !t.ReadOnly {
			limit.Stop()
			if !confirm() {
				return agent.ErrServiceDeclined
			}
			limit.Reset(serviceTimeout)
		}
		sent = true
		reply, err = s.call(tool, args)
		return err
	})
	if err != nil && sent {
		return agent.ServiceReply{}, fmt.Errorf("%w: %w", agent.ErrServiceUnclear, err)
	}
	return reply, err
}

func findTool(list []agent.ServiceTool, name string) (agent.ServiceTool, error) {
	i := slices.IndexFunc(list, func(t agent.ServiceTool) bool { return t.Name == name })
	if i < 0 {
		return agent.ServiceTool{}, agent.ErrNoServiceTool
	}
	return list[i], nil
}

// serviceText keeps the text of an MCP tool result.
func serviceText(content json.RawMessage, structured json.RawMessage) string {
	var plain string
	if json.Unmarshal(content, &plain) == nil {
		return plain
	}
	var parts []struct{ Type, Text string }
	_ = json.Unmarshal(content, &parts)
	var out []string
	for _, p := range parts {
		if p.Type == "text" {
			out = append(out, p.Text)
		} else {
			out = append(out, "["+p.Type+" omitted]")
		}
	}
	if len(out) == 0 && len(structured) > 0 && string(structured) != "null" {
		return string(structured)
	}
	return strings.Join(out, "\n")
}

type codexService struct {
	c         *rpc
	thread    string
	connector string
}

func openCodexService(w Wire, r agent.Request) (serviceSession, error) {
	c := &rpc{w: w}
	if err := initializeCodex(c, false); err != nil {
		return nil, err
	}
	config, _, err := codexOwnTools(c, r)
	if err != nil {
		return nil, err
	}
	access := codexAccessFor("")
	var thread struct{ Thread struct{ ID string } }
	if err := c.call("thread/start", object{"cwd": r.Dir, "ephemeral": true, "approvalPolicy": access.approval, "approvalsReviewer": access.reviewer, "sandbox": access.sandbox, "config": config}, &thread); err != nil {
		return nil, err
	}
	if thread.Thread.ID == "" {
		return nil, errors.New("codex did not open a thread")
	}
	if err := checkCodexApps(c, thread.Thread.ID, r.Connectors); err != nil {
		return nil, err
	}
	return codexService{c: c, thread: thread.Thread.ID, connector: r.Connectors[0].ID}, nil
}

func (s codexService) tools() ([]agent.ServiceTool, error) {
	var list struct {
		Data []struct {
			Name  string
			Tools map[string]struct {
				Name, Description string
				InputSchema       json.RawMessage
				Annotations       struct{ ReadOnlyHint bool }
				Meta              struct {
					ID string `json:"connector_id"`
				} `json:"_meta"`
			}
		}
	}
	if err := s.c.call("mcpServerStatus/list", object{"threadId": s.thread, "serverName": codexAppServer, "connectorId": s.connector, "detail": "toolsAndAuthOnly"}, &list); err != nil {
		return nil, err
	}
	var out []agent.ServiceTool
	for _, server := range list.Data {
		if server.Name != codexAppServer {
			continue
		}
		if len(server.Tools) > maxServiceTools {
			return nil, errServiceTools
		}
		for _, key := range slices.Sorted(maps.Keys(server.Tools)) {
			t := server.Tools[key]
			if t.Meta.ID == s.connector {
				out = append(out, agent.ServiceTool{Name: cmp.Or(t.Name, key), Description: t.Description, ReadOnly: t.Annotations.ReadOnlyHint, Input: t.InputSchema})
			}
		}
	}
	return out, nil
}

func (s codexService) describe(tool string) (agent.ServiceTool, error) {
	list, err := s.tools()
	if err != nil {
		return agent.ServiceTool{}, err
	}
	return findTool(list, tool)
}

func (s codexService) call(tool string, args json.RawMessage) (agent.ServiceReply, error) {
	var result struct {
		Content, StructuredContent json.RawMessage
		IsError                    bool
	}
	if err := s.c.call("mcpServer/tool/call", object{"threadId": s.thread, "server": codexAppServer, "tool": tool, "arguments": args}, &result); err != nil {
		return agent.ServiceReply{}, err
	}
	return agent.ServiceReply{Text: serviceText(result.Content, result.StructuredContent), Failed: result.IsError}, nil
}

type claudeService struct {
	w      Wire
	server claudeServer
}

func openClaudeService(w Wire, r agent.Request) (serviceSession, error) {
	usage := new(agent.Usage)
	if _, err := claudeProbe(w, "init", "initialize", usage); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(connectorWait)
	for {
		m, err := claudeProbe(w, claudeStatusID, "mcp_status", usage)
		if err != nil {
			return nil, err
		}
		servers, err := claudeServers(m.Response.Payload)
		if err != nil {
			return nil, err
		}
		for _, s := range servers {
			if s.Config.URL != r.Connectors[0].ID {
				return nil, errors.New("claude loaded an MCP server that hive did not allow")
			}
			switch s.Status {
			case "connected":
				return claudeService{w: w, server: s}, nil
			case "pending":
			default:
				return nil, fmt.Errorf("%s is not connected in claude; check /mcp", r.Connectors[0].Name)
			}
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("claude did not connect to %s in time", r.Connectors[0].Name)
		}
		time.Sleep(statusInterval)
	}
}

func (s claudeService) tools() ([]agent.ServiceTool, error) {
	var out []agent.ServiceTool
	for _, t := range s.server.Tools {
		out = append(out, agent.ServiceTool{Name: t.Name, ReadOnly: t.Annotations.ReadOnly})
	}
	return out, nil
}

// turn sends one message. Claude asks before every tool of a connector, and
// allow is the only way for a call to run.
func (s claudeService) turn(prompt string, allow func(tool string) json.RawMessage, result func(json.RawMessage) bool) (string, error) {
	if err := s.w.Send(object{"type": "user", "message": object{"role": "user", "content": prompt}}); err != nil {
		return "", err
	}
	for {
		var m claudeEnvelope
		if err := s.w.Receive(&m); err != nil {
			return "", err
		}
		switch m.Type {
		case "control_request":
			body := object{"behavior": "deny", "message": "Do not call this tool."}
			if m.Request.Subtype == "can_use_tool" {
				if args := allow(m.Request.Tool); args != nil {
					body = object{"behavior": "allow", "updatedInput": args}
				}
			}
			if err := s.w.Send(object{"type": "control_response", "response": object{"request_id": m.RequestID, "subtype": "success", "response": body}}); err != nil {
				return "", err
			}
		case "user":
			if result(m.Message) {
				return "", nil
			}
		case "result":
			if m.IsError || m.Subtype != "success" {
				return "", errors.New("claude could not use the service; check login and limits")
			}
			return m.Result, nil
		}
	}
}

// describe has the model copy the definition, because Claude Code does not
// report it in another way. The service still checks the arguments of each call.
func (s claudeService) describe(tool string) (agent.ServiceTool, error) {
	full := claudeToolName(s.server.Name, tool)
	text, err := s.turn("Do not call the tool "+full+`. Reply with one JSON object only, without a code fence: {"description": its description in at most 1000 characters, keeping the rules for the arguments, "input_schema": its exact JSON Schema}.`,
		func(string) json.RawMessage { return nil }, func(json.RawMessage) bool { return false })
	if err != nil {
		return agent.ServiceTool{}, err
	}
	from, to := strings.IndexByte(text, '{'), strings.LastIndexByte(text, '}')
	var out agent.ServiceTool
	if from < 0 || to < from || json.Unmarshal([]byte(text[from:to+1]), &out) != nil || !strings.HasPrefix(string(out.Input), "{") {
		return agent.ServiceTool{}, errServiceTools
	}
	tools, _ := s.tools()
	known, err := findTool(tools, tool)
	out.Name, out.ReadOnly = tool, known.ReadOnly
	return out, err
}

func (s claudeService) call(tool string, args json.RawMessage) (agent.ServiceReply, error) {
	full := claudeToolName(s.server.Name, tool)
	var reply agent.ServiceReply
	ran, got := false, false
	_, err := s.turn("Call the tool "+full+" once with an empty object. The host fills in the arguments.",
		func(asked string) json.RawMessage {
			if ran || asked != full {
				return nil
			}
			ran = true
			return args
		},
		func(message json.RawMessage) bool {
			var m struct {
				Content []struct {
					Type    string
					Content json.RawMessage
					IsError bool `json:"is_error"`
				}
			}
			if !ran || json.Unmarshal(message, &m) != nil {
				return false
			}
			for _, part := range m.Content {
				if part.Type == "tool_result" {
					reply, got = agent.ServiceReply{Text: serviceText(part.Content, nil), Failed: part.IsError}, true
				}
			}
			return got
		})
	if err == nil && !got {
		err = errors.New("claude did not call the tool")
	}
	return reply, err
}
