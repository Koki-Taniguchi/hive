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
			if !slices.Contains(f.launch.Args, "--mcp-config") || !strings.Contains(argv, `"mcpServers":{"hive"`) {
				t.Fatal(argv)
			}
		case "pi":
			if !strings.Contains(argv, "--agent-dir /temp --tools mcp__hive__*") || !slices.Contains(f.launch.Args, "--no-session") || slices.Contains(f.launch.Args, "--session-dir") || !slices.Contains(f.launch.Args, "--no-builtin-tools") || !slices.Contains(f.launch.Args, "--no-approve") || slices.Contains(f.launch.Args, "--no-mcp") {
				t.Fatal(argv)
			}
		case "agy":
			if !strings.Contains(string(data), `"mcpServers":[{"args":["mcp"`) || !strings.Contains(string(data), `"env":[]`) {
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
	codex := append(temporaryCodexArgs(), "-c", `mcp_servers.hive.command="/bin/hive"`, "-c", `mcp_servers.hive.args=["mcp","serve","x"]`, "-c", `mcp_servers.one.command="/bin/hive"`, "-c", `mcp_servers.one.args=["mcp","proxy","a b"]`)
	if got := codexArgs(r); !slices.Equal(got, codex) {
		t.Fatal(got)
	}
	base := []string{"--mode", "rpc", "--no-builtin-tools", "--no-extensions", "--no-approve", "--no-skills", "--no-prompt-templates", "--agent-dir", "/temporary"}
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
