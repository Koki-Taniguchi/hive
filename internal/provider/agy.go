package provider

import (
	"encoding/json"
	"errors"
	"maps"
	"math"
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

// agy ends the turn without a word once a request is declined. The other CLIs
// go on without it, so hive asks agy to do the same, up to this many times.
const maxAgyDeclines = 8

const agyGoOn = "The declined request stays declined. Do not repeat it or work around it. Go on with the task without it, under the same instructions, and finish with the complete answer that was asked for."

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
	prompting, declined := false, false
	c.request = func(p packet) (any, bool) {
		if p.Method != "session/request_permission" {
			return nil, false
		}
		choice, allowed := agyPermissionWithMode(p.Params, prompting && !out.stopped(), out.Session, r, h)
		if choice == "" {
			return object{"outcome": object{"outcome": "cancelled"}}, true
		}
		declined = declined || !allowed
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
			return agyPrompt(c, r, h, out, &declined)
		},
	}, nil
}

// agyPrompt runs the turn. declined is set while agy has said nothing since a
// request was declined.
func agyPrompt(c *rpc, r agent.Request, h agent.Hooks, out *answer, declined *bool) error {
	worked, billed, from := false, false, 0 // in the current prompt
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
			worked = true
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
				if strings.TrimSpace(content.Text) != "" {
					*declined = false
				}
				return appendText(out, h, content.Text)
			}
		case "usage_update":
			out.Usage.Context = m.Update.Used
			out.Usage.Capacity = m.Update.Size
		}
		return nil
	}
	text := r.Text()
	for n := range maxAgyDeclines + 1 {
		*declined, worked, from = false, n > 0, out.body.Len()
		var end struct {
			StopReason string
			Usage      agyTokens
		}
		if err := c.call("session/prompt", object{"sessionId": out.Session, "prompt": []object{{"type": "text", "text": text}}}, &end); err != nil {
			if n > 0 { // what this prompt used is unknown
				out.Usage.Tokens, out.Usage.Breakdown = nil, nil
			}
			return err
		}
		end.Usage.add(&out.Usage, n == 0)
		billed = end.Usage.TotalTokens != nil && *end.Usage.TotalTokens > 0
		worked = worked || out.Usage.Context != nil && *out.Usage.Context > 0
		if end.StopReason != "end_turn" {
			return errors.New("agy stopped before end_turn")
		}
		if !*declined {
			break
		}
		text = agyGoOn
	}
	// Antigravity ACP surfaces quota denials as a banner without billed tokens
	// while still returning end_turn. Once agy has worked, only a warning sign
	// tells the banner from an answer that quotes one.
	last := out.body.String()[from:]
	banner := strings.LastIndex(last, "⚠")
	if banner < 0 && !worked {
		banner = 0
	}
	if banner >= 0 && !billed {
		if kind := agyQuotaBanner(last[banner:]); kind != "" {
			out.body.Truncate(from + len(strings.TrimRight(last[:banner], " \n")))
			return out.limited(kind, nil)
		}
	}
	out.final(last)
	return nil
}

// agyTokens covers one session/prompt, not the session.
type agyTokens struct {
	TotalTokens, InputTokens, OutputTokens *int64
	CachedReadTokens, CachedWriteTokens    int64
}

// add leaves the sum unknown once a part of it is.
func (v agyTokens) add(sum *agent.Usage, first bool) {
	n, parts := v.TotalTokens, meter.Split(v.InputTokens, v.OutputTokens, v.TotalTokens, v.CachedReadTokens, v.CachedWriteTokens)
	switch {
	case n == nil || *n < 0 || !first && (sum.Tokens == nil || *n > math.MaxInt64-*sum.Tokens):
		sum.Tokens, sum.Breakdown = nil, nil
	case first:
		sum.Tokens, sum.Breakdown = n, parts
	default:
		sum.Tokens, sum.Breakdown = new(*sum.Tokens+*n), meter.Add(sum.Breakdown, parts)
	}
}

func agyQuotaBanner(text string) agent.LimitKind {
	text = strings.TrimSpace(text)
	if text == "" || len(text) > 512 {
		return ""
	}
	low := strings.ToLower(text)
	switch {
	case strings.Contains(low, "quota pool exhausted"),
		strings.Contains(low, "individual quota reached"),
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
