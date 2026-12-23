package provider

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

// A replay runs the public registry/driver path without spawning an installed
// CLI or reading a profile. Outbound JSON is decoded just as a real peer would.
type replay struct {
	in     *json.Decoder
	sent   []object
	launch Launch
	calls  int
	ended  bool
	// Most recordings of Codex leave out its configuration. Answer for a user
	// with one MCP server, and hide the exchange from the recording.
	config  bool // the recording has its own answer
	pending bool
	shifted bool
}

const codexConfig = `{"id":2,"result":{"config":{"features":{"hooks":false,"plugins":false,"apps":false,"skill_mcp_dependency_install":false},"mcp_servers":{"theirs":{"url":"private"}}}}}`

func (f *replay) Exchange(_ context.Context, l Launch, fn func(Wire) error) error {
	f.calls++
	f.ended, f.pending, f.shifted = false, false, false
	f.launch = l
	return fn(f)
}

// Dir is the empty directory that a transport provides on request.
func (f *replay) Dir() string { return "/empty" }

func (f *replay) Send(msg any) error {
	b, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	var decoded object
	if err := json.Unmarshal(b, &decoded); err != nil {
		return err
	}
	if decoded["method"] == "config/read" && !f.config {
		f.pending, f.shifted = true, true
		return nil
	}
	if f.shifted && decoded["method"] != nil {
		if id, ok := decoded["id"].(float64); ok {
			decoded["id"] = id - 1
		}
		if params, ok := decoded["params"].(object); ok && params["config"] != nil {
			servers := params["config"].(object)["mcp_servers"].(object)
			if !reflect.DeepEqual(servers["theirs"], object{"enabled": false}) {
				return errors.New("codex kept an MCP server of the user")
			}
			delete(params, "config")
		}
	}
	f.sent = append(f.sent, decoded)
	return nil
}
func (f *replay) Receive(msg any) error {
	// A read error ends the stream. Reject a second attempt at the
	// protocol boundary instead of spinning until the process times out.
	if f.ended {
		panic("provider read past the end of its response stream")
	}
	if f.pending {
		f.pending = false
		return json.Unmarshal([]byte(codexConfig), msg)
	}
	var err error
	if f.shifted {
		var v map[string]json.RawMessage
		if err = f.in.Decode(&v); err == nil {
			var id int
			if v["method"] == nil && json.Unmarshal(v["id"], &id) == nil {
				v["id"], _ = json.Marshal(id + 1)
			}
			data, _ := json.Marshal(v)
			err = json.Unmarshal(data, msg)
		}
	} else {
		err = f.in.Decode(msg)
	}
	f.ended = err != nil
	return err
}
func (f *replay) run(t *testing.T, name string, r agent.Request, h agent.Hooks) (agent.Result, error) {
	t.Helper()
	reg := New(f, []string{
		"HOME=/h", "PRIVATE_TOKEN=no", "PATH=/tools",
		"CODEX_HOME=/codex", "PI_CODING_AGENT_DIR=/pi",
		"CLAUDE_CONFIG_DIR=/claude", "ANTIGRAVITY_DATA_DIR=/agy",
		"OPENAI_API_KEY=dummy",
		"ANTHROPIC_API_KEY=dummy",
	})
	// These recordings include pre-existing sessions and explicit resume calls.
	recordedSessions(reg)
	conn, err := reg.Resolve(name, r.Model)
	if err != nil {
		t.Fatal(err)
	}
	return conn.Driver.Run(t.Context(), r, h)
}

// Production registries cannot opt into native session persistence. Keep
// playback of pre-existing recordings confined to synthetic transports.
func recordedSessions(reg *Registry) {
	for name, adapter := range reg.adapters {
		adapter.ephemeral = false
		reg.adapters[name] = adapter
	}
}

func request() agent.Request {
	return agent.Request{Key: "request", Dir: "/workspace", Prompt: "offline probe"}
}

//go:embed testdata/*.jsonl
var recordings embed.FS

func TestRecordedCLI(t *testing.T) {
	for _, tt := range []struct {
		name, file string
		expectErr  string
		methods    []string
		profile    string
	}{
		{"codex", "codex-0.177.4", "status \"failed\"", []string{"initialize", "initialized", "thread/start", "thread/inject_items", "turn/start"}, "CODEX_HOME=/codex"},
		{"claude", "claude-2.1.346", "", []string{"control_request", "user"}, "CLAUDE_CONFIG_DIR=/claude"},
		{"agy", "agy-1.5.32", "session/new rejected by provider (code -32603)", []string{"initialize", "session/new"}, "ANTIGRAVITY_DATA_DIR=/agy"},
		{"pi", "pi-1.10.0", "rejected prompt", []string{"get_state", "prompt"}, "PI_CODING_AGENT_DIR=/pi"},
	} {
		t.Run(tt.file, func(t *testing.T) {
			input, err := recordings.Open("testdata/" + tt.file + ".jsonl")
			if err != nil {
				t.Fatal(err)
			}
			defer input.Close()
			f := &replay{in: json.NewDecoder(input)}
			r := request()
			if tt.name == "claude" {
				r.Prompt = "/usage"
			}
			if tt.name == "codex" {
				r.Context = "local context"
			}
			out, err := f.run(t, tt.name, r, agent.Hooks{})
			if (tt.expectErr == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), tt.expectErr) {
				t.Fatalf("error=%v, output=%+v", err, out)
			}
			if err := f.Receive(new(any)); err != io.EOF {
				t.Fatal("unread recorded response", err)
			}
			if f.calls != 1 || f.launch.Binary != tt.name || f.launch.Dir != r.Dir || len(f.launch.Env) != 3 || !slices.Contains(f.launch.Env, tt.profile) {
				t.Fatal(f.calls, f.launch)
			}
			var methods []string
			for _, m := range f.sent {
				field := "method"
				if tt.name == "pi" || tt.name == "claude" {
					field = "type"
				}
				methods = append(methods, m[field].(string))
			}
			if !slices.Equal(tt.methods, methods) {
				t.Fatal(methods)
			}
			switch tt.name {
			case "claude":
				if out.Session != "claude-session" || out.Text != "redacted" || out.Usage.Tokens == nil || *out.Usage.Tokens != 0 {
					t.Fatal(out)
				}
			case "codex":
				if out.Session != "thread-recorded" {
					t.Fatal(out)
				}
				if !slices.Equal(f.launch.Args, codexArgs(agent.Request{})) {
					t.Fatal(f.launch)
				}
				p := f.sent[2]["params"].(object)
				if p["cwd"] != r.Dir || p["sandbox"] != "read-only" || p["approvalPolicy"] != "on-request" || p["developerInstructions"] != nil || p["ephemeral"] != nil {
					t.Fatal(p)
				}
				p = f.sent[3]["params"].(object)
				item := p["items"].([]any)[0].(object)
				block := item["content"].([]any)[0].(object)
				if p["threadId"] != out.Session || item["type"] != "message" || item["role"] != "user" || block["type"] != "input_text" || block["text"] != agent.ContextLabel+r.Context {
					t.Fatal(p)
				}
			case "pi":
				if out.Session != "/fixture/native-pi.jsonl" || out.Usage.Capacity != nil {
					t.Fatal(out)
				}
				for _, arg := range []string{"--no-tools", "--no-extensions", "--no-mcp", "--no-approve", "--no-skills", "--no-prompt-templates"} {
					if !slices.Contains(f.launch.Args, arg) {
						t.Fatal(f.launch)
					}
				}
			case "agy":
				p := f.sent[1]["params"].(object)
				if p["cwd"] != r.Dir || p["mcpServers"] == nil || f.sent[1]["jsonrpc"] != "2.0" {
					t.Fatal(p)
				}
			}
		})
	}
}
