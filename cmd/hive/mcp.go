package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"

	managedinfra "github.com/Koki-Taniguchi/hive/internal/infra/managed"
	"github.com/Koki-Taniguchi/hive/internal/infra/upstream"
	"github.com/Koki-Taniguchi/hive/internal/mcpconfig"
	"github.com/Koki-Taniguchi/hive/internal/terminal"
)

const mcpHelp = `hive mcp list [--json] [--scope user|project]
hive mcp get <name>
hive mcp add [--scope user|project] [--env KEY=ENV_VAR] <name> -- <command> [args...]
hive mcp add <name> --url <url> [--bearer-token-env-var <env-var> | --oauth]
  --client-id <id> --client-secret-env-var <env-var> --oauth-scope <scope> (repeatable)
hive mcp login <name> [--no-browser] [--callback-port <port>]
hive mcp logout <name>
hive mcp connect <name>   Relay MCP messages between stdin/stdout and the server
hive mcp enable|disable|remove <name>
hive mcp url              Show the address of hive's own MCP server
Settings apply to the current project by default. Use --project <dir> for another
project, or --scope user for all projects.
`

type mcpOptions struct {
	op, name, scope string
	json, headless  bool
	port            int
	server          mcpconfig.Server
}

func parseMCP(args []string) (mcpOptions, error) {
	var q mcpOptions
	bad := errors.New("invalid arguments; run hive mcp --help for usage")
	if len(args) == 0 {
		return q, bad
	}
	q.op, args = args[0], args[1:]
	var command []string
	if k := slices.Index(args, "--"); k >= 0 {
		if q.op != "add" || k == len(args)-1 {
			return q, bad
		}
		command, args = args[k+1:], args[:k]
	}
	f := flag.NewFlagSet("mcp", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	scope := f.String("scope", "project", "")
	project := f.String("project", "", "")
	var login bool
	var auth mcpconfig.OAuth
	switch q.op {
	case "list", "get":
		f.BoolVar(&q.json, "json", false, "")
	case "add":
		f.StringVar(&q.server.URL, "url", "", "")
		f.StringVar(&q.server.BearerEnv, "bearer-token-env-var", "", "")
		f.BoolVar(&login, "oauth", false, "")
		f.StringVar(&auth.ClientID, "client-id", "", "")
		f.StringVar(&auth.SecretEnv, "client-secret-env-var", "", "")
		f.Func("oauth-scope", "", func(v string) error { auth.Scopes = append(auth.Scopes, v); return nil })
		f.Func("env", "", func(v string) error {
			k, ref, ok := strings.Cut(v, "=")
			if !ok {
				ref = k
			}
			if !strings.HasPrefix(ref, "${") {
				ref = "${" + ref + "}"
			}
			if q.server.Env == nil {
				q.server.Env = map[string]string{}
			}
			if _, ok := q.server.Env[k]; ok {
				return bad
			}
			q.server.Env[k] = ref
			return nil
		})
	case "login":
		f.BoolVar(&q.headless, "no-browser", false, "")
		f.IntVar(&q.port, "callback-port", 0, "")
	case "enable", "disable", "remove", "logout", "connect":
	default:
		return q, bad
	}
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		q.name, args = args[0], args[1:]
	}
	err := f.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		return q, err
	}
	if err != nil || q.port < 0 || q.port > 65535 {
		return q, bad
	}
	if q.name == "" && f.NArg() == 1 {
		q.name = f.Arg(0)
	} else if f.NArg() != 0 {
		return q, bad
	}
	if (q.op == "list") != (q.name == "") || q.name != "" && !mcpconfig.ValidName(q.name) {
		return q, bad
	}
	switch *scope {
	case "project":
		dir, err := filepath.Abs(*project)
		if err != nil {
			return q, err
		}
		q.scope, err = filepath.EvalSymlinks(dir)
		if err != nil {
			return q, err
		}
	case "user":
	default:
		return q, bad
	}
	if q.op == "add" {
		if login || auth.ClientID != "" || auth.SecretEnv != "" || len(auth.Scopes) > 0 {
			q.server.OAuth = &auth
		}
		if len(command) > 0 {
			q.server.Command, q.server.Args = command[0], command[1:]
		}
		if err := q.server.Validate(); err != nil {
			return q, err
		}
	}
	return q, nil
}

func manageMCP(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	if len(args) == 1 && (args[0] == "help" || helpFlag(args[0])) {
		_, err := fmt.Fprint(out, mcpHelp)
		return err
	}
	q, err := parseMCP(args)
	if errors.Is(err, flag.ErrHelp) {
		_, err := fmt.Fprint(out, mcpHelp)
		return err
	}
	if err != nil {
		return err
	}
	dir, err := home()
	if err != nil {
		return err
	}
	store := upstream.Settings{Home: dir}
	if q.op == "connect" {
		return connectMCP(ctx, store, q, in, out)
	}
	if q.op != "list" && q.op != "get" {
		if q.op == "login" || q.op == "logout" {
			err = (loginFlow{in: in, out: out, listen: net.Listen, open: openAuthorization}).run(ctx, store, q)
		} else {
			err = store.Change(ctx, q.scope, q.name, q.op, q.server)
		}
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "MCP %s  %s\n", q.name, q.op)
		return err
	}
	rows, err := store.List(q.scope, os.LookupEnv)
	if err != nil {
		return err
	}
	if q.name != "" {
		i := slices.IndexFunc(rows, func(v upstream.Info) bool { return v.Name == q.name })
		if i < 0 {
			return errors.New("MCP server not found")
		}
		rows = rows[i : i+1]
	}
	if q.json {
		if q.name != "" {
			return json.NewEncoder(out).Encode(rows[0])
		}
		return json.NewEncoder(out).Encode(rows)
	}
	if len(rows) == 0 {
		fmt.Fprintln(out, "No external MCP servers configured.")
	}
	for _, v := range rows {
		fmt.Fprintln(out, strings.TrimSpace(fmt.Sprintf("%s  %s  %s  %s  %s", v.Name, v.Scope, v.Transport, v.State, terminal.Safe(v.Problem))))
	}
	return nil
}

// connectMCP lets another local program use a registered server, including its
// sign-in, without ever seeing the credentials.
func connectMCP(ctx context.Context, store upstream.Settings, q mcpOptions, in io.Reader, out io.Writer) error {
	if _, _, _, err := managedinfra.Load(store.Home); err != nil {
		return err
	}
	set := (upstream.Gateway{Settings: store, Env: os.Environ()}).Snapshot()(q.scope, q.scope)
	serve := set.Servers[q.name]
	if serve == nil {
		return errors.New("MCP server unavailable; check with hive mcp list")
	}
	// A blocked read of stdin cannot be interrupted. The pipe can, so the relay
	// ends as soon as the server does.
	r, w := io.Pipe()
	go func() {
		_, err := io.Copy(w, in)
		w.CloseWithError(err)
	}()
	return serve(ctx, r, keepOpen{out})
}

type keepOpen struct{ io.Writer }

func (keepOpen) Close() error { return nil }

// listMCP describes the servers of a project for the /mcp menu.
func listMCP(dir, project string) ([]terminal.MCPServer, error) {
	rows, err := (upstream.Settings{Home: dir}).List(project, os.LookupEnv)
	if err != nil {
		return nil, err
	}
	var servers []terminal.MCPServer
	for _, v := range rows {
		servers = append(servers, terminal.MCPServer(v))
	}
	return servers, nil
}
