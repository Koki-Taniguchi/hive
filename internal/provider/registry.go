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
	"slices"
	"strings"

	"hive/internal/agent"
	"hive/internal/policy"
)

type Launch struct {
	Binary string
	Args   []string
	Dir    string
	Env    []string
}

// Wire is newline-delimited JSON. The adapter, not the transport, understands
// notifications, request IDs, provider errors, or when a turn is complete.
type Wire interface {
	Send(any) error
	Receive(any) error
}

type Transport interface {
	Exchange(context.Context, Launch, func(Wire) error) error
}

type adapter struct {
	binary    string
	env       []string
	args      func(agent.Request) []string
	run       func(Wire, agent.Request, agent.Hooks, *answer) error
	transport Transport
}

type Registry struct{ adapters map[string]adapter }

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
		r.adapters[name] = adapter{binary: bin, args: args, run: run, env: child, transport: t}
	}
	add("codex", "codex", codexArgs, codexRun, "CODEX_HOME")
	add("claude", "claude", claudeArgs, claudeRun, "CLAUDE_CONFIG_DIR")
	add("agy", "agy", agyArgs, agyRun, "ANTIGRAVITY_DATA_DIR")
	add("pi", "pi", piArgs, piRun, "PI_CODING_AGENT_DIR", "PI_CODING_AGENT_SESSION_DIR")
	return r
}

func (r *Registry) Resolve(provider, model string) (agent.Connection, error) {
	if provider == "antigravity" {
		provider = "agy"
	}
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
	// Deliberately conservative: switching profiles must not reuse native state.
	// No environment values or credentials are written to the journal.
	profile := fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(a.env, "\x00"))))
	return agent.Connection{Target: policy.Target{Provider: provider, Model: model, Profile: profile}, Resumable: true, Driver: a}, nil
}

const maxReply = 1 << 20

type answer struct {
	agent.Result
	body bytes.Buffer
}

func (a adapter) Run(ctx context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
	for _, arg := range []string{r.ResumeID, r.Model} {
		if strings.HasPrefix(arg, "-") || strings.ContainsAny(arg, "\x00\r\n") || len(arg) > 4096 {
			return agent.Result{}, errors.New("invalid native session or model")
		}
	}
	var out answer
	cfg := Launch{Binary: a.binary, Dir: r.Dir, Args: a.args(r), Env: slices.Clone(a.env)}
	err := a.transport.Exchange(ctx, cfg, func(w Wire) error { return a.run(w, r, h, &out) })
	out.Text = out.body.String()
	return out.Result, err
}

func appendText(out *answer, h agent.Hooks, delta string) error {
	if out.body.Len()+len(delta) > maxReply {
		return errors.New("provider reply exceeds 1 MiB")
	}
	out.body.WriteString(delta)
	h.Write(delta)
	return nil
}

type object = map[string]any

func decode(b json.RawMessage, v any) error {
	if len(b) == 0 || string(b) == "null" || json.Unmarshal(b, v) != nil {
		return errors.New("malformed provider message")
	}
	return nil
}
