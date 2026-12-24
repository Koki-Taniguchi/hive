package terminal

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
)

func mcpClient(servers *[]MCPServer, run func(context.Context, []string) error) (Client, *bytes.Buffer) {
	var out bytes.Buffer
	return Client{
		Out: &out, Err: &out,
		Raw:        func() (func(), error) { return func() {}, nil },
		Width:      func() int { return 100 },
		MCPServers: func(string) ([]MCPServer, error) { return *servers, nil },
		Manage: func(ctx context.Context, kind string, args []string, _ string, _ host.Executor, _ io.Writer) error {
			if kind != "mcp" {
				return errors.New(kind)
			}
			return run(ctx, args)
		},
	}, &out
}

func TestMCPMenu(t *testing.T) {
	servers := []MCPServer{
		{Name: "browser", Scope: "user", Transport: "stdio", State: "configured"},
		{Name: "drive", Scope: "user", Transport: "http", State: "login_required"},
	}
	var calls []string
	c, out := mcpClient(&servers, func(_ context.Context, args []string) error {
		calls = append(calls, strings.Join(args, " "))
		switch args[0] {
		case "login":
			servers[1].State = "authorized"
		case "disable":
			servers[1].State, servers[1].Scope = "disabled", "project"
		case "enable":
			servers[1].State, servers[1].Scope = "disabled", "user"
		}
		return nil
	})
	// Sign in, then disable the third action, enable it twice, and leave.
	keys := "drive\r\r" + "drive\r\x1b[B\x1b[B\r" + "drive\r\r" + "drive\r\r" + "\x1b"
	c.handleMCP(t.Context(), dialogue{dir: "/repo"}, "", lineinput.New(strings.NewReader(keys), out))
	want := []string{
		"login drive --project /repo", "disable drive --project /repo",
		"enable drive --project /repo --scope project", "enable drive --project /repo --scope user",
	}
	if !slices.Equal(calls, want) {
		t.Fatalf("%q\n%s", calls, out)
	}
	for _, text := range []string{"needs sign-in", "signed in", "Sign in again", "Sign out", "ready", "In all projects"} {
		if !strings.Contains(out.String(), text) {
			t.Error("missing", text)
		}
	}
	servers[0].State, servers[0].Problem = "unavailable", "KEY is not set"
	if state, actions := servers[0].status(); state != "unavailable: KEY is not set" || len(actions) != 1 || actions[0].op != "disable" {
		t.Fatal(state, actions)
	}
}

func TestMCPCommands(t *testing.T) {
	var servers []MCPServer
	var got []string
	c, out := mcpClient(&servers, func(_ context.Context, args []string) error {
		got = args
		if args[0] == "remove" {
			return errors.New("no server in this scope")
		}
		return nil
	})
	run := func(arg string) string {
		got = nil
		out.Reset()
		c.handleMCP(t.Context(), dialogue{dir: "/repo"}, arg, lineinput.New(strings.NewReader(""), out))
		return strings.Join(got, " ")
	}
	for arg, want := range map[string]string{
		"list":                             "list --project /repo",
		"add local -- tool --flag":         "add local --project /repo -- tool --flag",
		"add --scope user local -- tool x": "add --project /repo --scope user local -- tool x",
	} {
		if args := run(arg); args != want {
			t.Errorf("%q: %q", arg, args)
		}
	}
	if run("remove x"); !strings.Contains(out.String(), "no server in this scope") {
		t.Fatal(out)
	}
	if args := run(""); args != "" || !strings.Contains(out.String(), "/mcp add") {
		t.Fatal(args, out)
	}
	// Without raw input the menu becomes a list.
	servers = []MCPServer{{Name: "one"}}
	c.Raw = nil
	if args := run(""); args != "list --project /repo" {
		t.Fatal(args)
	}
	c.MCPServers = func(string) ([]MCPServer, error) { return nil, errors.New("bad settings") }
	if run(""); !strings.Contains(out.String(), "bad settings") {
		t.Fatal(out)
	}
	c.Manage = nil
	if run(""); !strings.Contains(out.String(), "unavailable") {
		t.Fatal(out)
	}
}

func TestMCPSignInCanBeInterrupted(t *testing.T) {
	interrupts := make(chan struct{})
	var servers []MCPServer
	c, out := mcpClient(&servers, func(ctx context.Context, _ []string) error {
		interrupts <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	})
	c.Interrupts = interrupts
	c.handleMCP(t.Context(), dialogue{dir: "/repo"}, "login drive", nil)
	if !strings.Contains(out.String(), "Canceled") || strings.Contains(out.String(), "context") {
		t.Fatal(out)
	}
}
