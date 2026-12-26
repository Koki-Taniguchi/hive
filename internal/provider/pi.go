package provider

import (
	"bytes"
	"cmp"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"math"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/activity"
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
		args = []string{"--mode", "rpc", "--no-builtin-tools", "--no-extensions", "-e", "builtin:mcp", "--no-approve", "--no-skills", "--no-prompt-templates", "--agent-dir", r.Servers.PiDir}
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
	if r.Quick {
		args = append(args, "--thinking", "off")
	} else if r.Effort != "" {
		args = append(args, "--thinking", string(r.Effort))
	}
	return args
}

// Pi reads models.json with line comments and trailing commas. String
// literals come first in each pattern so that their contents stay intact.
var (
	piComment = regexp.MustCompile(`"(?:\\.|[^"\\])*"|//[^\n]*`)
	piComma   = regexp.MustCompile(`"(?:\\.|[^"\\])*"|,\s*[}\]]`)
	// No user info, query, escapes or alternative spellings of an address.
	piLoopback = regexp.MustCompile(`^https?://(?:localhost|127\.0\.0\.1|\[::1\])(?::[0-9]{1,5})?(?:/[A-Za-z0-9._~/-]*)?$`)
	piName     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
)

// Pi's own providers sign in to a service, even behind a local proxy, and
// may send their key elsewhere, for example to refresh a model catalog.
var piBuiltin = strings.Fields(`amazon-bedrock ant-ling anthropic azure baseten cerebras
	cloudflare-ai-gateway cloudflare-workers-ai deepseek fireworks github-copilot google
	google-ai-ultra google-vertex groq huggingface kimi-coding meta minimax minimax-cn mistral
	moonshotai moonshotai-cn nvidia openai openai-codex opencode opencode-go openrouter
	qwen-token-plan qwen-token-plan-cn qwen-token-plan-individual qwen-token-plan-individual-cn
	radius together typesafe vercel-ai-gateway xai xiaomi xiaomi-token-plan-ams
	xiaomi-token-plan-cn xiaomi-token-plan-sgp zai zai-coding-cn`)

type piFields = map[string]jsontext.Value

type piProvider struct {
	API                 string              `json:"api"`
	BaseURL             string              `json:"baseUrl"`
	APIKey              jsontext.Value      `json:"apiKey"`
	OAuth               jsontext.Value      `json:"oauth"`
	Headers             jsontext.Value      `json:"headers"`
	AuthHeader          bool                `json:"authHeader"`
	Compat              jsontext.Value      `json:"compat"`
	Models              []jsontext.Value    `json:"models"`
	ModelOverrides      map[string]piFields `json:"modelOverrides"`
	ImageOverrides      map[string]piFields `json:"imageModelOverrides"`
	ClassifierOverrides map[string]piFields `json:"classifierModelOverrides"`
}

// PiModel is a chat model with only the fields that are safe to copy.
type PiModel struct {
	ID               string
	fields, override object
}

// PiLocal is a verified provider that has no authentication and only ever
// contacts this machine.
type PiLocal struct {
	Models []PiModel
	fields object
}

// Only narrows the provider to one model. Pi uses the last of several entries
// with the same ID.
func (p PiLocal) Only(id string) (PiLocal, bool) {
	for _, m := range slices.Backward(p.Models) {
		if m.ID == id {
			p.Models = []PiModel{m}
			return p, true
		}
	}
	return PiLocal{}, false
}

// PiConfig renders a models.json that holds nothing but verified fields.
func PiConfig(local map[string]PiLocal) []byte {
	providers := object{}
	for name, p := range local {
		entry := maps.Clone(p.fields)
		rows, overrides := []object{}, object{}
		for _, m := range p.Models {
			rows = append(rows, m.fields)
			if len(m.override) > 0 {
				overrides[m.ID] = m.override
			}
		}
		entry["models"], entry["modelOverrides"] = rows, overrides
		providers[name] = entry
	}
	data, _ := json.Marshal(object{"providers": providers})
	return data
}

// The setting values that Pi defines. Any other string in a copied setting is
// dropped because it could be a credential.
var piWords = strings.Fields(`text image off minimal low medium high xhigh max
	openai openai-nosession openrouter deepseek ant-ling together baseten zai qwen
	chat-template qwen-chat-template string-thinking max_tokens max_completion_tokens
	thinking_token_budget thinking_budget thinking_budget_tokens
	thinking.enabled thinking.effort thinking.budget auto enabled disabled`)

var piSettings = strings.Fields(`reasoning thinkingLevelMap input inputLimits cost promptCache
	contextWindow maxTokens samplingParams samplingParamsByThinkingLevel compat`)

// piSafe drops unknown strings, and any list that contains one.
func piSafe(v any) (any, bool) {
	switch v := v.(type) {
	case string:
		return v, slices.Contains(piWords, v)
	case []any:
		for _, item := range v {
			if safe, ok := piSafe(item); !ok || !reflect.DeepEqual(safe, item) {
				return nil, false
			}
		}
	case map[string]any:
		safe := object{}
		for key, item := range v {
			if item, ok := piSafe(item); ok {
				safe[key] = item
			}
		}
		return safe, true
	}
	return v, true
}

func piCopy(from piFields) object {
	to := object{}
	for _, key := range piSettings {
		var v any
		if raw, ok := from[key]; ok && json.Unmarshal(raw, &v) == nil {
			if v, ok = piSafe(v); ok {
				to[key] = v
			}
		}
	}
	// The name is only a label, which the model list shows as is.
	var name string
	if json.Unmarshal(from["name"], &name) == nil && name != "" {
		to["name"] = name
	}
	return to
}

// keyless returns the provider with its chat models if it has no
// authentication and only ever contacts this machine.
func (p piProvider) keyless() (local PiLocal, ok bool) {
	if p.APIKey != nil || p.OAuth != nil || p.Headers != nil || p.AuthHeader || !piLoopback.MatchString(p.BaseURL) {
		return local, false
	}
	for _, overrides := range []map[string]piFields{p.ModelOverrides, p.ImageOverrides, p.ClassifierOverrides} {
		for _, v := range overrides {
			if v["headers"] != nil {
				return local, false
			}
		}
	}
	local.fields = piCopy(piFields{"compat": p.Compat})
	local.fields["baseUrl"] = p.BaseURL
	for _, raw := range p.Models {
		var m struct {
			ID      string         `json:"id"`
			Type    string         `json:"type"`
			API     string         `json:"api"`
			BaseURL string         `json:"baseUrl"`
			Headers jsontext.Value `json:"headers"`
		}
		var fields piFields
		if jsonv2.Unmarshal(raw, &m) != nil || jsonv2.Unmarshal(raw, &fields) != nil ||
			m.Headers != nil || m.BaseURL != "" && !piLoopback.MatchString(m.BaseURL) {
			return PiLocal{}, false
		}
		api, endpoint := cmp.Or(m.API, p.API), cmp.Or(m.BaseURL, p.BaseURL)
		if m.ID != "" && (m.Type == "" || m.Type == "chat") && slices.Contains([]string{"openai-completions", "openai-responses", "anthropic-messages"}, api) {
			entry := piCopy(fields)
			entry["id"], entry["api"], entry["baseUrl"] = m.ID, api, endpoint
			local.Models = append(local.Models, PiModel{ID: m.ID, fields: entry, override: piCopy(p.ModelOverrides[m.ID])})
		}
	}
	return local, len(local.Models) > 0
}

// PiKeyless finds the providers in models.json that Pi refuses to use only
// because they have no API key. A provider that has an
// entry in auth.json is never included. Malformed input yields no providers.
func PiKeyless(config, auth []byte) map[string]PiLocal {
	var stored map[string]jsontext.Value
	if jsonv2.Unmarshal(bytes.TrimPrefix(auth, []byte("\ufeff")), &stored) != nil {
		return nil
	}
	config = piComment.ReplaceAllFunc(bytes.TrimPrefix(config, []byte("\ufeff")), func(b []byte) []byte {
		if b[0] == '"' {
			return b
		}
		return nil
	})
	config = piComma.ReplaceAllFunc(config, func(b []byte) []byte {
		if b[0] == '"' {
			return b
		}
		return b[1:]
	})
	// This decoder rejects duplicate names and matches them exactly, so Pi
	// cannot read a different endpoint or key from the same file.
	var file struct {
		Providers map[string]piProvider `json:"providers"`
	}
	if jsonv2.Unmarshal(config, &file) != nil {
		return nil
	}
	// Pi ignores case when it looks up the provider of a requested model.
	spellings := map[string]int{}
	for name := range file.Providers {
		spellings[strings.ToLower(name)]++
	}
	found := map[string]PiLocal{}
	for name, p := range file.Providers {
		lower := strings.ToLower(name)
		if _, ok := stored[name]; ok || spellings[lower] > 1 || !piName.MatchString(name) || slices.Contains(piBuiltin, lower) {
			continue
		}
		if local, ok := p.keyless(); ok {
			found[name] = local
		}
	}
	return found
}

type piPacket struct {
	Error                     json.RawMessage
	ToolCallID, ToolName      string
	Args, Result              json.RawMessage
	IsError                   *bool
	Type, ID, Command, Method string
	Success, Aborted          bool
	ErrorMessage              string // of a compaction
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
	Message               json.RawMessage // a piMessage, or plain text in a UI request
}

type piMessage struct {
	Role, StopReason string
	ErrorMessage     json.RawMessage
	Content          json.RawMessage
	Usage            struct {
		TotalTokens, Input, Output *int64
		CacheRead, CacheWrite      int64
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

// piCancel declines a dialog, which Pi would otherwise wait for. The other
// UI requests are notifications.
func piCancel(w Wire, method, id string) error {
	switch method {
	case "select", "confirm", "input", "editor":
		return w.Send(object{"type": "extension_ui_response", "id": id, "cancelled": true})
	}
	return nil
}

func piRun(w Wire, r agent.Request, h agent.Hooks, out *answer) (err error) {
	if err := w.Send(object{"id": "state", "type": "get_state"}); err != nil {
		return err
	}
	sent, accepted, settled := false, false, false
	compactions := 0
	control := steering{wire: w, message: func(id, text string) object {
		return object{"type": "steer", "id": id, "message": text}
	}}
	defer control.close()
	var failed, incomplete, limited, lost bool
	var start int
	var partial string // streamed by a failed message that ended without text
	defer func() {
		if err != nil {
			out.body.WriteString(partial)
		}
	}()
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
				// A previously selected local model may disappear before a later
				// turn. Pi can then fall back to a remote model with a similar ID.
				// Check every qualified selection, even without a local profile.
				if name, id, qualified := strings.Cut(r.Model, "/"); qualified &&
					(m.Data.Model.Provider != name || m.Data.Model.ID != id) {
					return errors.New("pi selected a different model, refusing to send")
				}
				out.Usage.Model = m.Data.Model.ID
				if m.Data.Model.Provider != "" && m.Data.Model.ID != "" {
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
					return errors.New("pi rejected prompt; check the model and provider configuration")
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
		case "compaction_end":
			if sent && !settled {
				compactions++
				out.trace.EndNamed(fmt.Sprintf("compact-%d", compactions), activity.Other, "ContextCompaction", resultState(m.Aborted || len(m.ErrorMessage) > 0), nil, "", m.ErrorMessage)
			}
		case "extension_ui_request":
			if err := piCancel(w, m.Method, m.ID); err != nil {
				return err
			}
		case "message_start":
			var msg piMessage
			if err := decode(m.Message, &msg); err != nil {
				return err
			}
			if msg.Role == "assistant" {
				start = out.body.Len()
			}
		case "message_update":
			if sent && m.AssistantMessageEvent.Type == "thinking_delta" {
				h.Think(m.AssistantMessageEvent.Delta)
			}
			if sent && m.AssistantMessageEvent.Type == "text_delta" {
				partial = "" // a retry replaces it
				if err := appendText(out, h, m.AssistantMessageEvent.Delta); err != nil {
					return err
				}
			}
		case "message_end":
			var msg piMessage
			if err := decode(m.Message, &msg); err != nil {
				return err
			}
			if !sent || msg.Role != "assistant" {
				continue
			}
			failed = msg.StopReason == "error" || msg.StopReason == "aborted"
			limited = msg.StopReason == "error" && http429(msg.ErrorMessage)
			lost = msg.StopReason == "error" && piLost(msg.ErrorMessage)
			var blocks []struct{ Type, Text string }
			if msg.Content != nil {
				if err := decode(msg.Content, &blocks); err != nil {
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
				if !failed || final.Len() > 0 {
					partial = ""
				} else if out.body.Len() > start {
					partial = string(out.body.Bytes()[start:])
				}
				out.body.Truncate(start)
				out.body.WriteString(final.String())
				out.FinalOffset = 0
				if msg.StopReason == "stop" {
					out.final(final.String())
				}
				start = out.body.Len()
			}
			v := msg.Usage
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
