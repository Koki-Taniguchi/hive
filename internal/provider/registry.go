// Package provider translates each CLI's protocol into the agent contract.
// A child process owns exactly one turn. Protocol state never crosses clients.
package provider

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

// PlainText asks a single-document command for its raw UTF-8 output.
// Streaming protocol messages and ordinary responses still use JSON.
type PlainText string

type Launch struct {
	SingleDocument bool
	TemporaryAgy   bool
	// EmptyDir runs the child in a fresh workspace. The Wire reports its
	// absolute path as Dir() string for protocols that also send a cwd.
	EmptyDir bool
	Binary   string
	Args     []string
	Dir      string
	Env      []string
}

// Wire is newline-delimited JSON. The adapter, not the transport, understands
// notifications, request IDs, provider errors, or when a turn is complete.
type Wire interface {
	// A control request and an approval reply can write concurrently.
	// Implementations must serialize complete frames. Receive has one reader.
	Send(any) error
	Receive(any) error
}

type Transport interface {
	Exchange(context.Context, Launch, func(Wire) error) error
}

type ToolBinder interface {
	Bind(context.Context, agent.Request, string, []string) (*agent.ToolSet, func(), error)
}

type adapter struct {
	ephemeral bool
	tools     ToolBinder
	binary    string
	env       []string
	args      func(agent.Request) []string
	run       func(Wire, agent.Request, agent.Hooks, *answer) error
	transport Transport
}

type Registry struct {
	adapters map[string]adapter
	Tools    ToolBinder
}

func New(t Transport, env []string) *Registry {
	r := &Registry{adapters: make(map[string]adapter)}
	add := func(name, bin string, args func(agent.Request) []string, run func(Wire, agent.Request, agent.Hooks, *answer) error, keys ...string) {
		allowed := append([]string{"HOME", "PATH", "USER", "LOGNAME", "LANG", "LC_ALL", "LC_CTYPE", "TMPDIR", "TZ", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME"}, keys...)
		var child []string
		for _, pair := range env {
			k, _, ok := strings.Cut(pair, "=")
			if ok && slices.Contains(allowed, k) {
				child = append(child, pair)
			}
		}
		slices.Sort(child)
		r.adapters[name] = adapter{binary: bin, args: args, run: run, env: child, transport: t, ephemeral: true}
	}
	add("codex", "codex", codexArgs, codexRun, "CODEX_HOME")
	add("claude", "claude", claudeArgs, claudeRun, "CLAUDE_CONFIG_DIR")
	add("agy", "agy", agyArgs, agyRun, "ANTIGRAVITY_DATA_DIR")
	add("pi", "pi", piArgs, piRun, "PI_CODING_AGENT_DIR")
	return r
}

func Capabilities(name string) agent.Capabilities {
	switch policy.CanonicalProvider(name) {
	case "", "codex":
		return agent.Capabilities{Models: true, Plan: true, Steer: true, Questions: true, Limits: true}
	case "claude":
		return agent.Capabilities{Models: true, Plan: true, Questions: true, Limits: true}
	case "agy":
		return agent.Capabilities{Models: true, Limits: true}
	case "pi":
		return agent.Capabilities{Models: true, Steer: true}
	}
	return agent.Capabilities{}
}

func (r *Registry) Resolve(provider, model string) (agent.Connection, error) {
	provider = policy.CanonicalProvider(provider)
	if provider == "" {
		provider = "codex"
	}
	if model == "Default" {
		model = ""
	}
	a, ok := r.adapters[provider]
	if !ok {
		return agent.Connection{}, fmt.Errorf("unknown provider %q (codex, claude, agy, pi)", provider)
	}
	a.tools = r.Tools
	// Deliberately conservative: switching profiles must not reuse native state.
	// No environment values or credentials are written to the journal.
	profile := fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(a.env, "\x00"))))
	conn := agent.Connection{Capabilities: Capabilities(provider), Target: policy.Target{Provider: provider, Model: model, Profile: profile}, Resumable: !a.ephemeral, Driver: a}
	if conn.Capabilities.Models {
		conn.ReadModels = a.readModels
	}
	if conn.Capabilities.Limits {
		conn.ReadLimits = a.readLimits
	}
	return conn, nil
}

const maxReply = 1 << 20

type answer struct {
	trace activity.Trace
	agent.Result
	body bytes.Buffer
}

func (a adapter) Run(ctx context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
	if err := r.Permission.Validate(a.binary); err != nil {
		return agent.Result{}, err
	}
	if r.Plan {
		if !Capabilities(a.binary).Plan || r.Permission != "" || r.Delegate != nil || r.Upstreams != nil || r.Servers != nil {
			return agent.Result{}, errors.New("invalid provider, permission or tools for plan mode")
		}
		// Questions have a separate hook and stay available. A plan can
		// never authorize a tool, escalate permissions or resume native state.
		h.Confirm = nil
		r.Ephemeral = true
	}
	if r.ReadOnly {
		if r.Plan || r.Permission != "" || r.Grant.Secret != "" || r.Delegate != nil || r.Upstreams != nil || r.Servers != nil {
			return agent.Result{}, errors.New("a read-only run takes no permission, plan or tools")
		}
		h.Confirm, h.Input = nil, nil
		r.Ephemeral = true
	}
	r.Ephemeral = a.ephemeral || r.Ephemeral
	if r.Ephemeral && r.ResumeID != "" {
		return agent.Result{}, errors.New("cannot attach a saved session to a temporary turn")
	}
	r.Quick = r.Quick && (r.Effort == "" || r.Effort == policy.EffortLow)
	if r.Quick {
		r.Effort = policy.EffortLow
	}
	if err := r.Effort.ValidateFor(a.binary); err != nil {
		return agent.Result{}, err
	}
	for _, arg := range []string{r.ResumeID, r.Model} {
		if strings.HasPrefix(arg, "-") || strings.ContainsAny(arg, "\x00\r\n") || len(arg) > 4096 {
			return agent.Result{}, errors.New("invalid native session or model")
		}
	}
	if r.Grant.Secret != "" {
		if a.tools == nil {
			return agent.Result{}, errors.New("MCP bridge is not configured")
		}
		servers, release, err := a.tools.Bind(ctx, r, a.binary, a.env)
		if err != nil {
			return agent.Result{}, err
		}
		defer release()
		if r.Plan && (servers == nil || len(servers.Servers) != 1 || servers.Servers["hive"].Command == "") {
			return agent.Result{}, errors.New("plan mode only permits the local hive tools")
		}
		r.Servers = servers
	}
	var out answer
	out.trace = activity.Trace{Observe: h.Activity, Details: h.Details}
	// Record provider reasoning into the saved activity log even when the
	// caller has no live Thinking hook (print mode, queue, background, children).
	live := h
	h.Thinking = func(text string) {
		out.trace.Think(text)
		live.Think(text)
	}
	h.Narration = func(text string) {
		out.trace.Narrate(text)
		live.Narrate(text)
	}
	cfg := Launch{TemporaryAgy: r.Ephemeral && a.binary == "agy", Binary: a.binary, Dir: r.Dir, Args: a.args(r), Env: slices.Clone(a.env)}
	if r.Ephemeral && a.binary == "claude" {
		cfg.Env = claudeTemporaryEnv(cfg.Env)
	}
	if a.binary == "claude" && r.ReadOnly {
		// It would delay its exit, and so the answer, to upload telemetry.
		cfg.Env = append(cfg.Env, "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1")
	}
	if a.binary == "claude" && r.Quick {
		// Models since Opus 5.5, Sonnet 5.5 and Haiku 5.5 only follow the effort.
		cfg.Env = append(cfg.Env, "MAX_THINKING_TOKENS=0")
	}
	if a.binary == "claude" && r.ReadOnly && r.Dir == "" && r.Instructions != "" {
		// Under the coding agent's own system prompt, small models refuse
		// one-off work or answer as that agent.
		cfg.Args = append(cfg.Args, "--system-prompt", r.Instructions)
		r.Instructions = ""
	}
	// A read-only request without a project must never inherit hive's cwd.
	// agy also needs isolation for asides: it allows writes without asking.
	cfg.EmptyDir = r.ReadOnly && (r.Dir == "" || a.binary == "agy")
	err := a.transport.Exchange(ctx, cfg, func(w Wire) error {
		if cfg.EmptyDir {
			placed, ok := w.(interface{ Dir() string })
			if !ok || !filepath.IsAbs(placed.Dir()) {
				return fmt.Errorf("%s needs an empty directory for a read-only run", a.binary)
			}
			r.Dir = placed.Dir()
		}
		return a.run(w, r, h, &out)
	})
	if r.Ephemeral {
		// Provider IDs are only useful to correlate messages on this wire.
		// Never return them to the journal, even on error or interruption.
		out.Session = ""
	}
	var rpcErr rpcFailure
	if errors.As(err, &rpcErr) && rpcErr.rate && (rpcErr.Method == "turn/start" || rpcErr.Method == "session/prompt") {
		err = out.limited(agent.RateLimit, nil)
	}
	out.Activity = out.trace.Close()
	out.Text = out.body.String()
	return out.Result, err
}

func (out *answer) final(text string) {
	if strings.TrimSpace(text) != "" && bytes.HasSuffix(out.body.Bytes(), []byte(text)) {
		out.FinalOffset = out.body.Len() - len(text)
	}
}

func appendText(out *answer, h agent.Hooks, delta string) error {
	if delta != "" {
		out.FinalOffset = 0
	}
	if out.body.Len()+len(delta) > maxReply {
		return errors.New("provider reply exceeds 1 MiB")
	}
	out.body.WriteString(delta)
	h.Write(delta)
	return nil
}

type object = map[string]any

func decode(b json.RawMessage, v any) error {
	if bytes.Equal(bytes.TrimSpace(b), []byte("null")) || json.Unmarshal(b, v) != nil {
		return errors.New("malformed provider message")
	}
	return nil
}
