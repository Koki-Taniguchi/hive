package upstream

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"maps"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/infra/mcpauth"
	"github.com/Koki-Taniguchi/hive/internal/infra/mcphttp"
	"github.com/Koki-Taniguchi/hive/internal/mcpconfig"
)

// Gateway is scoped to the environment of the process running the turn.
// Snapshot reads files before the journal's read transaction begins.
type Gateway struct {
	Settings
	Env       []string
	Transport http.RoundTripper
}

func (g Gateway) Snapshot() agent.SelectUpstreams {
	catalog, loadErr := g.Load()
	connectors, connectorErr := g.Connectors()
	grants := mcpauth.Snapshot(g.Home)
	env := map[string]string{}
	for _, pair := range g.Env {
		if key, value, ok := strings.Cut(pair, "="); ok {
			env[key] = value
		}
	}
	lookup := func(k string) (string, bool) { v, ok := env[k]; return v, ok }
	return func(project, dir string) *agent.Upstreams {
		allowed := allowedConnectors(connectors, project)
		if loadErr != nil {
			return &agent.Upstreams{Connectors: allowed, Warning: "cannot load MCP settings; check with hive mcp list"}
		}
		servers := catalog.Effective(project)
		result := &agent.Upstreams{Connectors: allowed, Servers: map[string]agent.Upstream{}}
		hash := sha256.New()
		var warnings []string
		for _, name := range slices.Sorted(maps.Keys(servers)) {
			spec := servers[name]
			if !spec.Active() {
				continue
			}
			v, err := spec.Resolve(lookup)
			if err != nil {
				warnings = append(warnings, name+" ("+err.Error()+")")
				continue
			}
			switch {
			case spec.Command != "":
				result.Servers[name] = command(dir, v, lookup)
			default:
				endpoint := mcphttp.Endpoint{URL: spec.URL, Transport: g.Transport}
				if spec.OAuth != nil {
					account := g.account(catalog, project, name, v)
					account.Transport = g.Transport
					if !grants.Has(account) {
						warnings = append(warnings, name+" (hive mcp login "+name+")")
						continue
					}
					endpoint.Token = account.Token
				} else if v.Bearer != "" {
					endpoint.Token = func(context.Context) (string, error) { return v.Bearer, nil }
				}
				result.Servers[name] = endpoint.Serve
			}
			io.WriteString(hash, spec.ID(name))
		}
		if len(warnings) > 0 {
			result.Warning = "excluded from MCP: " + strings.Join(warnings, ", ")
		}
		if connectorErr != nil {
			result.Warning = strings.TrimPrefix(result.Warning+"; cannot read connectors.json, so all connectors are off", "; ")
		}
		if len(result.Servers) > 0 {
			result.Identity = hex.EncodeToString(hash.Sum(nil))
		}
		return result
	}
}

var errCommand = errors.New("MCP command failed")

func command(dir string, v mcpconfig.Resolved, lookup mcpconfig.Lookup) agent.Upstream {
	env := maps.Clone(v.Environment)
	for _, key := range []string{"HOME", "PATH", "TMPDIR", "LANG", "LC_ALL", "LC_CTYPE", "TZ", "USER", "LOGNAME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME"} {
		if _, explicit := env[key]; !explicit {
			if value, ok := lookup(key); ok {
				env[key] = value
			}
		}
	}
	return func(ctx context.Context, in io.ReadCloser, out io.WriteCloser) error {
		cmd := exec.CommandContext(ctx, v.Spec.Command, v.Spec.Args...)
		cmd.Dir = dir
		cmd.Env = []string{}
		for _, key := range slices.Sorted(maps.Keys(env)) {
			cmd.Env = append(cmd.Env, key+"="+env[key])
		}
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
		cmd.WaitDelay = time.Second
		// Never forward stderr or the subprocess's error. Both may include secrets.
		cmd.Stdout = mcphttp.CancelWriter(ctx, out)
		writer, err := cmd.StdinPipe()
		if err != nil || cmd.Start() != nil {
			return errCommand
		}
		done := make(chan struct{})
		go func() { defer close(done); defer writer.Close(); _, _ = io.Copy(writer, in) }()
		err = cmd.Wait()
		// A subprocess can exit before the client half-closes its request pipe.
		_ = in.Close()
		<-done
		if ctx.Err() != nil {
			// Cancel does nothing after the command itself has exited, but its
			// children can outlive it.
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			return ctx.Err()
		}
		if err != nil {
			return errCommand
		}
		return nil
	}
}
