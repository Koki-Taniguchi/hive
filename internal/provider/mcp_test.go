package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

type toolbox struct {
	err    error
	refuse error // returned when a turn adopts prepared tools
	turn   agent.Request
	closed atomic.Bool
}

func (b *toolbox) Bind(_ context.Context, q agent.Request, _ string, _ []string) (*agent.ToolSet, func(), error) {
	return &agent.ToolSet{Servers: map[string]agent.ToolCommand{"hive": {Command: "/apps/hi ve", Args: []string{"mcp", "serve", "--session", "/a"}}}, PiDir: "/temp", SessionDir: "/sessions"}, func() { b.closed.Store(true) }, b.err
}

func (b *toolbox) Prepare(ctx context.Context, q agent.Request, name string, env []string) (*agent.ToolSet, func(agent.Request) error, func(), error) {
	set, release, err := b.Bind(ctx, q, name, env)
	return set, func(turn agent.Request) error { b.turn = turn; return b.refuse }, release, err
}

func TestBoundMCPAdapters(t *testing.T) {
	r := request()
	r.Grant = agent.Grant{Run: r.Key, Secret: "secret-token"}
	for _, name := range []string{"codex", "claude", "pi", "agy"} {
		f := script("")
		if name == "agy" {
			f = script(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}`)
		}
		reg := New(f, []string{"HOME=/safe"})
		box := &toolbox{}
		reg.Tools = box
		conn, err := reg.Resolve(name, "")
		if err != nil {
			t.Fatal(err)
		}
		_, err = conn.Driver.Run(t.Context(), r, agent.Hooks{})
		if !errors.Is(err, io.EOF) || !box.closed.Load() {
			t.Fatal(name, err, box)
		}
		argv := strings.Join(f.launch.Args, " ")
		data, _ := json.Marshal(f.sent)
		if strings.Contains(argv+string(data)+strings.Join(f.launch.Env, " "), r.Grant.Secret) {
			t.Fatal("secret leaked")
		}
		switch name {
		case "codex":
			if !slices.Contains(f.launch.Args, `mcp_servers.hive.command="/apps/hi ve"`) || !slices.Contains(f.launch.Args, `mcp_servers.hive.args=["mcp","serve","--session","/a"]`) {
				t.Fatal(argv)
			}
		case "claude":
			if !slices.Contains(f.launch.Args, "--mcp-config") || !strings.Contains(argv, `"mcpServers":{"hive":{"alwaysLoad":true,`) {
				t.Fatal(argv)
			}
		case "pi":
			if !strings.Contains(argv, "--agent-dir /temp --tools mcp__hive__*") || !slices.Contains(f.launch.Args, "--no-session") || slices.Contains(f.launch.Args, "--session-dir") || !slices.Contains(f.launch.Args, "--no-builtin-tools") || !slices.Contains(f.launch.Args, "--no-approve") || slices.Contains(f.launch.Args, "--no-mcp") {
				t.Fatal(argv)
			}
		case "agy":
			if !strings.Contains(string(data), `"mcpServers":[{"args":["mcp"`) || !strings.Contains(string(data), `"env":[]`) || !strings.Contains(string(data), `"_meta":{"antigravity":{"eagerMcpServers":["hive"]}}`) {
				t.Fatal(string(data))
			}
		}
	}
	for _, b := range []ToolBinder{nil, &toolbox{err: io.ErrClosedPipe}} {
		reg := New(nil, nil)
		reg.Tools = b
		conn, _ := reg.Resolve("codex", "")
		if _, err := conn.Driver.Run(t.Context(), r, agent.Hooks{}); err == nil {
			t.Fatal(b)
		}
	}
}
func TestExactMCPArguments(t *testing.T) {
	r := request()
	r.Ephemeral = true
	r.Servers = &agent.ToolSet{Servers: map[string]agent.ToolCommand{
		"one":  {Command: "/bin/hive", Args: []string{"mcp", "proxy", "a b"}},
		"hive": {Command: "/bin/hive", Args: []string{"mcp", "serve", "x"}},
	}, PiDir: "/temporary", SessionDir: "/native"}
	codex := append(temporaryCodexArgs(), "-c", `mcp_servers.hive.command="/bin/hive"`, "-c", `mcp_servers.hive.args=["mcp","serve","x"]`, "-c", `mcp_servers.hive.omit_tools_from=["deferred"]`, "-c", `mcp_servers.one.command="/bin/hive"`, "-c", `mcp_servers.one.args=["mcp","proxy","a b"]`)
	if got := codexArgs(r); !slices.Equal(got, codex) {
		t.Fatal(got)
	}
	if got := claudeArgs(r); !slices.Contains(got, `{"mcpServers":{"hive":{"alwaysLoad":true,"args":["mcp","serve","x"],"command":"/bin/hive"},"one":{"args":["mcp","proxy","a b"],"command":"/bin/hive"}}}`) {
		t.Fatal(got)
	}
	base := []string{"--mode", "rpc", "--no-builtin-tools", "--no-extensions", "-e", "builtin:mcp", "--no-approve", "--no-skills", "--no-prompt-templates", "--agent-dir", "/temporary"}
	if got := piArgs(r); !slices.Equal(got, append(base, "--tools", "mcp__hive__*,mcp__one__*", "--no-session")) {
		t.Fatal(got)
	}
	r.Ephemeral = false
	if got := piArgs(r); !slices.Equal(got, append(base, "--session-dir", "/native", "--tools", "mcp__hive__*,mcp__one__*")) {
		t.Fatal(got)
	}
}

func TestTemporaryRequestOverridesRegistry(t *testing.T) {
	for _, temporary := range []bool{false, true} {
		f := script("")
		reg := New(f, []string{"HOME=/h"})
		recordedSessions(reg)
		conn, _ := reg.Resolve("agy", "")
		r := request()
		r.Ephemeral = temporary
		_, err := conn.Driver.Run(t.Context(), r, agent.Hooks{})
		if !errors.Is(err, io.EOF) || f.launch.TemporaryAgy != temporary {
			t.Fatal(temporary, err, f.launch)
		}
	}
}

// Skill folders may be read without a prompt. A path that could change the
// meaning of the rule keeps the prompt.
func TestClaudeMayReadOfferedSkills(t *testing.T) {
	r := request()
	r.SkillDirs = []string{"/h/skills/a", "relative", "/h/skills/b)*", "/h/my skills/c"}
	want := `{"permissions":{"allow":["Read(//h/skills/a/**)","Read(//h/my skills/c/**)"]}}`
	args := claudeArgs(r)
	if i := slices.Index(args, "--settings"); i < 0 || args[i+1] != want {
		t.Fatal(args)
	}
}

func TestCodexAsksBeforeAnExternalTool(t *testing.T) {
	const call = `{"id":"e","method":"mcpServer/elicitation/request","params":{"threadId":"x","turnId":"t","serverName":"docs","mode":"form","_meta":{"codex_approval_kind":"mcp_tool_call","persist":["session","always"],"tool_name":"find","tool_params":{"q":"go"}},"message":"Allow?","requestedSchema":{"type":"object","properties":{}}}}`
	run := func(raw string, change func(*agent.Request), allow bool) (string, int) {
		r := request()
		r.Servers = &agent.ToolSet{Servers: map[string]agent.ToolCommand{"docs": {Command: "/hive"}}}
		if change != nil {
			change(&r)
		}
		var asked []agent.Approval
		w := script(`{"id":1,"result":{}}{"id":2,"result":{"thread":{"id":"x"}}}{"id":3,"result":{"turn":{"id":"t"}}}` + raw + `{"method":"turn/completed","params":{"threadId":"x","turn":{"id":"t","status":"completed"}}}`)
		if err := codexRun(w, r, agent.Hooks{Confirm: func(a agent.Approval) agent.Decision {
			asked = append(asked, a)
			return agent.Decision{Allow: allow}
		}}, &answer{}); err != nil {
			t.Fatal(err)
		}
		if len(asked) == 1 && (asked[0].Action != "codex mcp__docs__find" || asked[0].Details != `{"q":"go"}` || asked[0].Run != r.Key) {
			t.Fatal(asked)
		}
		last := w.sent[len(w.sent)-1]
		data, _ := json.Marshal(last["result"])
		return string(data), len(asked)
	}
	const accept, decline = `{"action":"accept","content":{}}`, `{"action":"decline","content":null}`
	for _, allow := range []bool{true, false} {
		want := decline
		if allow {
			want = accept
		}
		if got, asked := run(call, nil, allow); got != want || asked != 1 {
			t.Fatal(allow, got, asked)
		}
	}
	for _, pair := range [][2]string{
		{`"docs"`, `"theirs"`}, {`"form"`, `"url"`}, {`"properties":{}`, `"properties":{"token":{"type":"string"}}`}, {`"mcp_tool_call"`, `"other"`},
		{`"find"`, `""`}, {`"turnId":"t"`, `"turnId":"old"`}, {`,"tool_params":{"q":"go"}`, ``},
	} {
		if got, asked := run(strings.Replace(call, pair[0], pair[1], 1), nil, true); got != decline || asked != 0 {
			t.Fatal(pair, got, asked)
		}
	}
	if got, asked := run(call, func(r *agent.Request) { r.Servers = nil }, true); got != decline || asked != 0 {
		t.Fatal(got, asked)
	}
}

func TestAntigravityNamesTheToolItAsksAbout(t *testing.T) {
	const ask = `{"sessionId":"s","toolCall":{"name":"NAME","title":"MCP Tool","rawInput":INPUT},"options":[{"kind":"allow_once","optionId":"Y"}]}`
	for _, tc := range []struct{ name, input, want string }{
		{"call_mcp_tool", `{"ServerName":"docs","ToolName":"save"}`, "agy mcp__docs__save"},
		{"call_mcp_tool", `{"ServerName":"docs"}`, "agy MCP Tool"},
		{"call_mcp_tool", `[]`, "agy MCP Tool"},
		{"run_command", `{"ServerName":"docs","ToolName":"save"}`, "agy MCP Tool"},
	} {
		var got string
		agyPermission(json.RawMessage(strings.NewReplacer("NAME", tc.name, "INPUT", tc.input).Replace(ask)), true, "s", "run", agent.Hooks{Confirm: func(a agent.Approval) agent.Decision {
			got = a.Action
			return agent.Decision{}
		}})
		if got != tc.want {
			t.Error(tc, got)
		}
	}
}
