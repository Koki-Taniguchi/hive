package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"hive/internal/agent"
)

func codexArgs(agent.Request) []string { return []string{"app-server", "--stdio"} }

type codexTurn struct {
	req      agent.Request
	hooks    agent.Hooks
	out      *answer
	thread   string
	turn     string
	status   string
	streamed map[string]bool
}

func codexRun(w Wire, req agent.Request, h agent.Hooks, out *answer) error {
	s := codexTurn{req: req, hooks: h, out: out, streamed: map[string]bool{}}
	c := rpc{w: w, request: s.approval, notify: s.notice}
	var hello struct{ UserAgent string }
	if err := c.call("initialize", object{"clientInfo": object{"name": "hive", "version": "0.1.0"}, "capabilities": object{"experimentalApi": false}}, &hello); err != nil {
		return err
	}
	if err := c.send(object{"method": "initialized", "params": object{}}); err != nil {
		return err
	}

	method := "thread/start"
	params := object{"cwd": req.Dir, "approvalPolicy": "on-request", "sandbox": "read-only"}
	if req.Model != "" {
		params["model"] = req.Model
	}
	if req.ResumeID != "" {
		method = "thread/resume"
		params["threadId"] = req.ResumeID
		params["excludeTurns"] = true
	}
	var thread struct{ Thread struct{ ID string } }
	if err := c.call(method, params, &thread); err != nil {
		return err
	}
	id := thread.Thread.ID
	if id == "" || (req.ResumeID != "" && req.ResumeID != id) {
		return errors.New("codex returned a different thread")
	}
	out.Session = id
	if req.Context != "" {
		// Never override the user's developerInstructions. Historical input
		// is a quoted user message. A transport error has ambiguous delivery.
		item := object{"type": "message", "role": "user", "content": []object{{"type": "input_text", "text": agent.ContextLabel + req.Context}}}
		if err := c.call("thread/inject_items", object{"threadId": id, "items": []object{item}}, nil); err != nil {
			return err
		}
	}
	// Only a turn started by this call can own output and approval requests.
	// The server may replay old notifications during resume or injection.
	s.thread = id
	var accepted struct{ Turn struct{ ID string } }
	if err := c.call("turn/start", object{"threadId": s.thread, "input": []object{{"type": "text", "text": req.Prompt}}}, &accepted); err != nil {
		return err
	}
	if accepted.Turn.ID == "" || (s.turn != "" && s.turn != accepted.Turn.ID) {
		return errors.New("codex turn identity mismatch")
	}
	s.turn = accepted.Turn.ID
	for s.status == "" {
		if _, err := c.read(); err != nil {
			return err
		}
	}
	if s.status != "completed" {
		return fmt.Errorf("codex turn ended with status %q", s.status)
	}
	return nil
}

func (s *codexTurn) approval(p packet) (any, bool) {
	var a struct {
		ThreadID, TurnID, Command, Cwd, Kind, GrantRoot, EnvironmentID string
		NetworkApprovalContext, AdditionalPermissions                  *json.RawMessage
		AvailableDecisions                                             []json.RawMessage
	}
	ok := decode(p.Params, &a) == nil && s.thread != "" && s.thread == a.ThreadID && s.turn != "" && s.turn == a.TurnID
	switch p.Method {
	case "item/commandExecution/requestApproval", "item/fileChange/requestApproval":
		decision := "decline"
		canAccept := a.AvailableDecisions == nil || slices.ContainsFunc(a.AvailableDecisions, func(d json.RawMessage) bool { return string(d) == `"accept"` })
		// Granting roots, network changes, policies, or an unspecified operation
		// requires a richer UI. Do not treat any of them as a shell command.
		simple := p.Method == "item/commandExecution/requestApproval" && a.Command != "" &&
			a.NetworkApprovalContext == nil && a.AdditionalPermissions == nil &&
			a.GrantRoot == "" && a.EnvironmentID == "" &&
			(a.Kind == "" || a.Kind == "command")
		if ok && simple && canAccept && s.hooks.Ask(s.req.Key, "codex command", a.Cwd+"\n"+a.Command) {
			decision = "accept"
		}
		return object{"decision": decision}, true
	case "item/permissions/requestApproval":
		return object{"permissions": object{}, "scope": "turn"}, true
	case "mcpServer/elicitation/request":
		return object{"action": "decline", "content": nil}, true
	case "item/tool/requestUserInput":
		// Do not invent answers, in particular for secret questions.
		return object{"answers": object{}}, true
	}
	return nil, false
}

func (s *codexTurn) notice(p packet) error {
	if p.Method == "account/rateLimits/updated" {
		var n struct{ RateLimits codexLimits }
		if err := decode(p.Params, &n); err != nil {
			return err
		}
		n.RateLimits.merge(&s.out.Usage)
		return nil
	}
	switch p.Method {
	case "turn/started", "turn/completed", "item/agentMessage/delta", "item/completed", "thread/tokenUsage/updated":
	default:
		return nil
	}
	var n struct {
		ThreadID, TurnID, ItemID, Delta string
		Turn                            struct{ ID, Status string }
		Item                            struct{ ID, Type, Text string }
		TokenUsage                      struct {
			Total, Last        struct{ TotalTokens *int64 }
			ModelContextWindow *int64
		}
	}
	if err := decode(p.Params, &n); err != nil {
		return err
	}
	if n.ThreadID != s.thread || s.thread == "" {
		return nil
	}
	if p.Method == "turn/started" && n.Turn.ID != "" && s.turn == "" {
		s.turn = n.Turn.ID
	}
	if s.turn == "" {
		return nil
	}
	if p.Method == "turn/completed" {
		if n.Turn.ID == s.turn {
			if n.Turn.Status == "" {
				return errors.New("codex omitted completion status")
			}
			s.status = n.Turn.Status
		}
		return nil
	}
	if n.TurnID != s.turn {
		return nil
	}
	switch p.Method {
	case "item/agentMessage/delta":
		s.streamed[n.ItemID] = true
		return appendText(s.out, s.hooks, n.Delta)
	case "item/completed":
		if n.Item.Type == "agentMessage" && !s.streamed[n.Item.ID] {
			s.streamed[n.Item.ID] = true
			return appendText(s.out, s.hooks, n.Item.Text)
		}
	case "thread/tokenUsage/updated":
		s.out.Usage.SessionTokens = n.TokenUsage.Total.TotalTokens
		s.out.Usage.Context = n.TokenUsage.Last.TotalTokens
		s.out.Usage.Capacity = n.TokenUsage.ModelContextWindow
	}
	return nil
}

type codexWindow struct {
	UsedPercent        *float64
	WindowDurationMins *int64
	ResetsAt           *int64
}
type codexLimits struct {
	LimitID            string
	Primary, Secondary *codexWindow
}

func (l codexLimits) merge(u *agent.Usage) {
	for i, w := range []*codexWindow{l.Primary, l.Secondary} {
		if w == nil || w.UsedPercent == nil {
			continue
		}
		label := []string{"primary", "secondary"}[i]
		if w.WindowDurationMins != nil {
			switch *w.WindowDurationMins {
			case 300:
				label = "5h"
			case 10080:
				label = "weekly"
			default:
				label = fmt.Sprintf("%dmin", *w.WindowDurationMins)
			}
		}
		if l.LimitID != "" {
			label = l.LimitID + "/" + label
		}
		addQuota(u, label, *w.UsedPercent, w.ResetsAt)
	}
}
func addQuota(u *agent.Usage, name string, percent float64, reset *int64) {
	q := agent.Quota{Name: name, UsedPercent: percent}
	// Invalid epochs should not prevent the entire turn from being saved.
	if reset != nil && *reset >= 0 && *reset <= 253402300799 {
		at := time.Unix(*reset, 0).UTC()
		q.ResetsAt = &at
	}
	for i, prev := range u.Limits {
		if prev.Name == name {
			u.Limits[i] = q
			return
		}
	}
	u.Limits = append(u.Limits, q)
}
