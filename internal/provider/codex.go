package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/meter"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

func codexArgs(r agent.Request) []string {
	args := []string{"app-server", "--stdio"}
	if r.Ephemeral {
		// These overrides apply to this app-server process only. In particular
		// leave project instructions and the user's on-disk config intact.
		args = append(args, "-c", "features.memories=false", "-c", "memories.generate_memories=false", "-c", "memories.use_memories=false", "-c", `history.persistence="none"`)
	}
	// MCP servers and skills come from hive, never from the user's Codex settings.
	for _, key := range codexExtensions(r) {
		args = append(args, "-c", "features."+key+"=false")
	}
	if len(r.Connectors) > 0 {
		args = append(args, "-c", "features.apps=true")
	}
	args = append(args, "-c", "skills.include_instructions=false", "-c", "skills.bundled.enabled=false")
	if r.Servers != nil {
		for _, name := range slices.Sorted(maps.Keys(r.Servers.Servers)) {
			server := r.Servers.Servers[name]
			cmd, _ := json.Marshal(server.Command)
			argv, _ := json.Marshal(server.Args)
			key := "mcp_servers." + name
			args = append(args, "-c", key+".command="+string(cmd), "-c", key+".args="+string(argv))
			if name == "hive" {
				// Otherwise the model has to search for each tool before a call.
				args = append(args, "-c", key+`.omit_tools_from=["deferred"]`)
			}
		}
	}
	return args
}

type codexTurn struct {
	patches    patchPreviews
	req        agent.Request
	hooks      agent.Hooks
	out        *answer
	servers    map[string]bool // provided by hive for this process
	thread     string
	turn       string
	status     string
	failedBy   agent.LimitKind
	lost       bool
	streamed   map[string]bool
	outputSent map[string]bool
	scripts    codexScripts
	thoughtGap string // what still separates the reasoning so far from the next part
}

func initializeCodex(c *rpc, experimental bool) error {
	var hello struct{ UserAgent string }
	if err := c.call("initialize", object{"clientInfo": object{"name": "hive", "version": "0.1.0"}, "capabilities": object{"experimentalApi": experimental}}, &hello); err != nil {
		return err
	}
	return c.send(object{"method": "initialized", "params": object{}})
}

func codexRun(w Wire, req agent.Request, h agent.Hooks, out *answer) error {
	ready, err := openCodex(w, req, h, out)
	if err != nil {
		return err
	}
	return ready.run(req, h, out)
}

// openCodex creates the thread. Codex then starts the user's MCP servers and
// connects to its service in the background.
func openCodex(w Wire, req agent.Request, h agent.Hooks, out *answer) (opened, error) {
	s := &codexTurn{req: req, hooks: h, out: out, streamed: map[string]bool{}, outputSent: map[string]bool{}}
	if req.Servers != nil && !req.Plan && !req.ReadOnly {
		s.servers = map[string]bool{}
		for name := range req.Servers.Servers {
			s.servers[name] = true
		}
	}
	if len(req.Connectors) > 0 {
		if s.servers == nil {
			s.servers = map[string]bool{}
		}
		s.servers[codexAppServer] = true
	}
	c := &rpc{w: w, request: s.approval, notify: s.notice}
	if err := initializeCodex(c, req.Plan || req.Ephemeral); err != nil {
		return opened{}, err
	}

	var plan *codexPreset
	if req.Plan {
		var err error
		if plan, err = planPreset(c); err != nil {
			return opened{}, err
		}
	}
	method := "thread/start"
	access := codexAccessOf(req)
	params := object{"cwd": req.Dir, "approvalPolicy": access.approval, "sandbox": access.sandbox}
	if req.Ephemeral {
		params["ephemeral"] = true
		params["approvalsReviewer"] = access.reviewer
		params["experimentalRawEvents"] = true // for codexScripts
	}
	config, err := codexOwnTools(c, req)
	if err != nil {
		return opened{}, err
	}
	params["config"] = config
	if req.Model != "" {
		params["model"] = req.Model
	}
	if req.ResumeID != "" {
		method = "thread/resume"
		params["threadId"] = req.ResumeID
		params["excludeTurns"] = true
	}
	var thread struct {
		codexEffectiveAccess
		Model  string
		Thread struct {
			ID        string
			Ephemeral bool
			Path      *string
		}
	}
	if err := c.call(method, params, &thread); err != nil {
		return opened{}, err
	}
	if req.Ephemeral && (!thread.Thread.Ephemeral || thread.Thread.Path != nil) {
		return opened{}, errors.New("codex did not create an ephemeral thread, refusing to send")
	}
	if req.Ephemeral && !access.matches(thread.codexEffectiveAccess) {
		return opened{}, errors.New("codex returned different or missing permission settings, refusing to send")
	}
	id := thread.Thread.ID
	if id == "" || (req.ResumeID != "" && req.ResumeID != id) {
		return opened{}, errors.New("codex returned a different thread")
	}
	if err := checkCodexApps(c, id, req.Connectors); err != nil {
		return opened{}, err
	}
	out.Session = id
	out.Usage.Model = thread.Model
	return opened{
		read: func() error { _, err := c.read(); return err },
		run: func(req agent.Request, h agent.Hooks, now *answer) error {
			if now != out {
				now.Session, now.Usage = out.Session, out.Usage
			}
			s.req, s.hooks, s.out = req, h, now
			return s.start(c, id, plan)
		},
	}, nil
}

func (s *codexTurn) start(c *rpc, id string, plan *codexPreset) error {
	req, h, out := s.req, s.hooks, s.out
	prompt := req.Text()
	if req.Context != "" {
		prompt = req.Prompt // the rest is injected below
	}
	start := object{"threadId": id, "input": []object{{"type": "text", "text": prompt}}, "summary": "auto"}
	if req.Effort != "" {
		start["effort"] = string(req.Effort)
	}
	if plan != nil {
		if strings.TrimSpace(out.Usage.Model) == "" {
			return errors.New("codex did not report a model for plan mode")
		}
		// The mode settings can override the top-level turn effort.
		// Keep the preset only when no level was requested.
		effort := plan.Effort
		if req.Effort != "" {
			effort = new(string(req.Effort))
		}
		// A null developer_instructions selects the server's built-in plan
		// instructions. Use the actual thread model, including the default.
		start["collaborationMode"] = object{"mode": "plan", "settings": object{
			"model": out.Usage.Model, "reasoning_effort": effort, "developer_instructions": nil,
		}}
	}
	if req.Context != "" {
		// Never override the user's developerInstructions. Historical input
		// is a quoted user message. A transport error has ambiguous delivery.
		content := []object{{"type": "input_text", "text": agent.ContextLabel + req.Context}}
		if req.Instructions != "" {
			content = slices.Insert(content, 0, object{"type": "input_text", "text": req.Instructions})
		}
		item := object{"type": "message", "role": "user", "content": content}
		if err := c.call("thread/inject_items", object{"threadId": id, "items": []object{item}}, nil); err != nil {
			return err
		}
	}
	// Only a turn started by this call can own output and approval requests.
	// The server may replay old notifications during resume or injection.
	s.thread = id
	var accepted struct{ Turn struct{ ID string } }
	if err := c.call("turn/start", start, &accepted); err != nil {
		return err
	}
	if accepted.Turn.ID == "" || (s.turn != "" && s.turn != accepted.Turn.ID) {
		return errors.New("codex turn identity mismatch")
	}
	s.turn = accepted.Turn.ID
	control := steering{wire: c.w, message: func(requestID, text string) object {
		return object{"id": requestID, "method": "turn/steer", "params": object{
			"threadId": id, "expectedTurnId": accepted.Turn.ID,
			"input": []object{{"type": "text", "text": text}},
		}}
	}}
	defer control.close()
	if s.status == "" {
		control.publish(h)
	}
	for s.status == "" {
		p, err := c.read()
		if err != nil {
			return err
		}
		control.codexReply(p, s.turn)
	}
	if s.status == "failed" && s.failedBy != "" {
		return out.limited(s.failedBy, nil)
	}
	if s.status == "failed" && s.lost {
		return fmt.Errorf("codex: %w", agent.ErrConnectionLost)
	}
	if s.status != "completed" {
		return fmt.Errorf("codex turn ended with status %q", s.status)
	}
	return nil
}

func (s *codexTurn) approval(p packet) (any, bool) {
	var a struct {
		ThreadID, TurnID, ItemID, Command, Cwd, Kind, EnvironmentID string
		GrantRoot                                                   *string
		NetworkApprovalContext, AdditionalPermissions               *json.RawMessage
		AvailableDecisions                                          []json.RawMessage
	}
	ok := decode(p.Params, &a) == nil && s.status == "" && s.thread != "" && s.thread == a.ThreadID && s.turn != "" && s.turn == a.TurnID
	switch p.Method {
	case "item/commandExecution/requestApproval", "item/fileChange/requestApproval":
		decision := "decline"
		canAccept := a.AvailableDecisions == nil || slices.ContainsFunc(a.AvailableDecisions, func(d json.RawMessage) bool { return string(d) == `"accept"` })
		// The user skipped these prompts. Codex only asks because of the apps.
		skip := s.req.Permission == policy.Bypass
		// Single-use confirmation never grants a root, external environment,
		// additional permissions, or a policy amendment.
		single := ok && canAccept && a.GrantRoot == nil && a.EnvironmentID == "" &&
			a.NetworkApprovalContext == nil && a.AdditionalPermissions == nil
		if p.Method == "item/fileChange/requestApproval" {
			if ok {
				patch := s.patches.take(a.ItemID)
				if single && patch != "" && a.Command == "" && a.Kind == "" && (skip || s.hooks.Ask(s.req.Key, agent.FileChangeAction, patch)) {
					decision = "accept"
				}
			}
		} else if single && strings.TrimSpace(a.Command) != "" && (a.Kind == "" || a.Kind == "command") && (skip || s.hooks.Ask(s.req.Key, "codex command", a.Cwd+"\n"+a.Command)) {
			decision = "accept"
		}
		return object{"decision": decision}, true
	case "item/permissions/requestApproval":
		return object{"permissions": object{}, "scope": "turn"}, true
	case "mcpServer/elicitation/request":
		if ok && s.allowTool(p.Params) {
			return object{"action": "accept", "content": object{}}, true
		}
		return object{"action": "decline", "content": nil}, true
	case "item/tool/requestUserInput":
		return s.questions(p.Params, ok && strings.TrimSpace(a.ItemID) != ""), true
	}
	return nil, false
}

// Codex asks through an elicitation before it calls an MCP tool. Confirm that one
// call only: never a form, a link, a lasting approval or an unknown server.
func (s *codexTurn) allowTool(raw json.RawMessage) bool {
	var q struct {
		ServerName, Mode string
		RequestedSchema  struct{ Properties map[string]json.RawMessage }
		Meta             struct {
			Kind   string          `json:"codex_approval_kind"`
			Tool   string          `json:"tool_name"`
			Params json.RawMessage `json:"tool_params"`
		} `json:"_meta"`
	}
	if decode(raw, &q) != nil || !s.servers[q.ServerName] || q.Mode != "form" || len(q.RequestedSchema.Properties) != 0 || q.Meta.Kind != "mcp_tool_call" || strings.TrimSpace(q.Meta.Tool) == "" || len(q.Meta.Params) == 0 {
		return false
	}
	// As for commands, the user skipped these prompts except for the apps.
	skip := s.req.Permission == policy.Bypass && q.ServerName != codexAppServer
	return skip || agent.AsksItself(q.ServerName, q.Meta.Tool) || s.hooks.Ask(s.req.Key, "codex mcp__"+q.ServerName+"__"+q.Meta.Tool, string(q.Meta.Params))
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
	case "error", "turn/started", "turn/completed", "item/started", "item/commandExecution/outputDelta", "item/fileChange/patchUpdated", "item/agentMessage/delta", "item/reasoning/summaryTextDelta", "item/reasoning/summaryPartAdded", "item/reasoning/textDelta", "item/completed", "rawResponseItem/completed", "thread/tokenUsage/updated":
	default:
		return nil
	}
	var n struct {
		ThreadID, TurnID, ItemID, Delta string
		Turn                            struct {
			ID, Status string
			Error      *codexFailure
		}
		Error      codexFailure
		WillRetry  *bool
		Changes    json.RawMessage
		Item       codexItem
		TokenUsage struct {
			Total, Last struct {
				TotalTokens, InputTokens, OutputTokens   *int64
				CachedInputTokens, CacheWriteInputTokens int64
			}
			ModelContextWindow *int64
		}
	}
	if err := decode(p.Params, &n); err != nil {
		return err
	}
	if n.ThreadID != s.thread || s.thread == "" {
		return nil
	}
	if p.Method == "turn/started" && s.turn == "" {
		if n.Turn.ID == "" {
			return errors.New("codex omitted turn ID")
		}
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
			if n.Turn.Error != nil {
				s.failedBy, s.lost = n.Turn.Error.kind(), n.Turn.Error.lost()
			}
		}
		return nil
	}
	if n.TurnID != s.turn || s.status != "" {
		return nil
	}
	switch p.Method {
	case "error":
		if n.WillRetry != nil && !*n.WillRetry {
			s.failedBy, s.lost = n.Error.kind(), n.Error.lost()
		}
	case "item/commandExecution/outputDelta":
		if s.out.trace.Delta(n.ItemID, n.Delta) {
			s.outputSent[n.ItemID] = true
		}
	case "rawResponseItem/completed":
		s.scripts.record(&s.out.trace, p.Params)
	case "item/started":
		s.activityItem(n.Item, false)
		s.scripts.itemStarted(n.Item)
		if n.Item.Type == "fileChange" {
			s.patches.start(n.Item.ID, s.req.Dir, n.Item.Status, n.Item.Changes)
		}
	case "item/fileChange/patchUpdated":
		s.patches.update(n.ItemID, s.req.Dir, n.Changes)
	case "item/agentMessage/delta":
		s.streamed[n.ItemID] = true
		return appendText(s.out, s.hooks, n.Delta)
	case "item/reasoning/summaryTextDelta", "item/reasoning/textDelta":
		if n.Delta != "" {
			s.hooks.Think(n.Delta)
			if strings.TrimSpace(n.Delta) != "" {
				s.thoughtGap = "\n\n"
			}
			newlines := len(n.Delta) - len(strings.TrimRight(n.Delta, "\n"))
			s.thoughtGap = s.thoughtGap[min(newlines, len(s.thoughtGap)):]
		}
	case "item/reasoning/summaryPartAdded":
		// Separate reasoning summary parts so consecutive parts do not run together.
		s.hooks.Think(s.thoughtGap)
		s.thoughtGap = ""
	case "item/completed":
		if n.Item.Type == "reasoning" {
			// Separate consecutive reasoning items without emitting a blank thought.
			s.hooks.Think(s.thoughtGap)
			s.thoughtGap = ""
		}
		s.activityItem(n.Item, true)
		s.patches.take(n.Item.ID)
		if n.Item.Type == "plan" && s.req.Plan {
			return s.proposal(n.Item)
		}
		if n.Item.Type == "agentMessage" {
			if !s.streamed[n.Item.ID] {
				s.streamed[n.Item.ID] = true
				if err := appendText(s.out, s.hooks, n.Item.Text); err != nil {
					return err
				}
			}
			if n.Item.Phase == "final_answer" {
				s.out.final(n.Item.Text)
			}
		}
	case "thread/tokenUsage/updated":
		v := n.TokenUsage.Total
		if v.TotalTokens != nil && *v.TotalTokens < 0 {
			v.TotalTokens = nil
		}
		s.out.Usage.SessionTokens = v.TotalTokens
		if s.req.Ephemeral {
			s.out.Usage.Tokens = v.TotalTokens
			s.out.Usage.Breakdown = meter.Split(v.InputTokens, v.OutputTokens, v.TotalTokens, v.CachedInputTokens, v.CacheWriteInputTokens)
		}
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
	if !validWindow(name) || percent < 0 || math.IsNaN(percent) || percent > math.MaxFloat64 {
		return
	}
	q := agent.Quota{Name: name, UsedPercent: percent, ResetsAt: resetAt(reset)}
	for i, prev := range u.Limits {
		if prev.Name == name {
			u.Limits[i] = q
			return
		}
	}
	if len(u.Limits) < 128 {
		u.Limits = append(u.Limits, q)
	}
}
