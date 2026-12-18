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

	"github.com/Koki-Taniguchi/hive/internal/infra/upstream"
	"github.com/Koki-Taniguchi/hive/internal/mcpconfig"
	"github.com/Koki-Taniguchi/hive/internal/terminal"
)

const mcpHelp = `hive mcp list [--json] [--scope user|project]
hive mcp get 名前
hive mcp add [--scope user|project] [--env 名前=環境変数名] 名前 -- コマンド [引数...]
hive mcp add 名前 --url URL [--bearer-token-env-var 名前 | --oauth]
  --client-id ID --client-secret-env-var 環境変数名 --oauth-scope 権限（複数指定可）
hive mcp login 名前 [--no-browser] [--callback-port ポート]
hive mcp logout 名前
hive mcp enable|disable|remove 名前
設定は標準で今のプロジェクトが対象です。--scope user は全プロジェクトに適用します。
`

type mcpOptions struct {
	op, name, scope string
	json, headless  bool
	port            int
	server          mcpconfig.Server
}

func parseMCP(args []string) (mcpOptions, error) {
	var q mcpOptions
	bad := errors.New("引数を確認してください。hive mcp --help で設定方法を表示します")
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
	case "enable", "disable", "remove", "logout":
	default:
		return q, bad
	}
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		q.name, args = args[0], args[1:]
	}
	if f.Parse(args) != nil || q.port < 0 || q.port > 65535 {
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
		dir, err := os.Getwd()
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
	if len(args) == 1 && (args[0] == "--help" || args[0] == "help") {
		_, err := fmt.Fprint(out, mcpHelp)
		return err
	}
	q, err := parseMCP(args)
	if err != nil {
		return err
	}
	dir, err := home()
	if err != nil {
		return err
	}
	store := upstream.Settings{Home: dir}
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
			return errors.New("MCP サーバーが見つかりません")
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
		fmt.Fprintln(out, "外部 MCP サーバーは未登録です")
	}
	for _, v := range rows {
		fmt.Fprintln(out, strings.TrimSpace(fmt.Sprintf("%s  %s  %s  %s  %s", v.Name, v.Scope, v.Transport, v.State, terminal.Safe(v.Problem))))
	}
	return nil
}
