// Package mcpdir gives each provider a private, disposable MCP configuration.
// Only the path to the owner-only grant appears on a command line.
package mcpdir

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/infra/private"
	"github.com/Koki-Taniguchi/hive/internal/mcpconfig"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

// Owner answers one session's tool requests in the process running its turn.
// Authorize checks the grant before a connection to the named server opens.
type Owner struct {
	Tools     agent.Upstream
	Authorize func(ctx context.Context, server string) error
}

type Binder struct {
	Home, Executable string
	Resolve          func(string) string
	// Without an owner, each MCP process opens the journal itself.
	Own func(agent.Grant, *agent.Delegate) Owner
	// OwnLater serves a CLI that starts before its turn. The owner allows no
	// calls until activate receives the grant of the turn.
	OwnLater func(policy.Tools) (owner Owner, activate func(agent.Grant, *agent.Delegate))
}

// Prepare binds the tools of a turn that does not exist yet. The grant on disk
// is a placeholder: it only identifies the session, and authorizes nothing.
// The external servers that the user registered start with the CLI. Access
// identifies them, so a turn with other servers does not match.
func (b Binder) Prepare(ctx context.Context, r agent.Request, binary string, env []string) (*agent.ToolSet, func(agent.Request) error, func(), error) {
	if b.OwnLater == nil || r.Delegate != nil {
		return nil, nil, nil, errUnavailable
	}
	owner, activate := b.OwnLater(r.Access)
	b.Own = func(agent.Grant, *agent.Delegate) Owner { return owner }
	set, release, err := b.Bind(ctx, r, binary, env)
	if err != nil {
		return nil, nil, nil, err
	}
	return set, func(turn agent.Request) error {
		if turn.Grant.Run != turn.Key || turn.Grant.Secret == "" || turn.Access != r.Access {
			return errUnavailable
		}
		activate(turn.Grant, turn.Delegate)
		return nil
	}, release, nil
}

func (b Binder) Bind(ctx context.Context, r agent.Request, binary string, env []string) (*agent.ToolSet, func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	exe := b.Executable
	if b.Resolve != nil {
		exe = b.Resolve(exe)
	}
	if !filepath.IsAbs(b.Home) || !filepath.IsAbs(exe) || r.Key == "" || r.Grant.Run != r.Key || r.Grant.Secret == "" {
		return nil, nil, errors.New("invalid tool binding")
	}
	dir, err := os.MkdirTemp(b.Home, "mcp-run-")
	if err != nil {
		return nil, nil, err
	}
	lease, err := private.LeaseRun(dir)
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, nil, err
	}
	release := func() { _ = private.ReleaseRun(dir, lease) }
	server := agent.ToolCommand{Command: exe, Args: []string{"mcp", "serve", "--session", dir}}
	set := &agent.ToolSet{Servers: map[string]agent.ToolCommand{"hive": server}}
	streams := map[string]agent.Upstream{}
	var owner Owner
	if b.Own != nil {
		owner = b.Own(r.Grant, r.Delegate)
		// The MCP process trusts an owner's stream and skips its own check.
		if owner.Tools == nil || owner.Authorize == nil {
			release()
			return nil, nil, errUnavailable
		}
		streams[ownServer] = whileConnected(owner.Tools)
		authorize := owner.Authorize
		owner.Authorize = func(ctx context.Context, server string) error {
			// Losing the grant file ends the session, as it does without an owner.
			if _, g, err := Read(dir); err != nil || g != r.Grant {
				return errUnavailable
			}
			return authorize(ctx, server)
		}
	}
	if r.Upstreams != nil {
		for name, handler := range r.Upstreams.Servers {
			if !mcpconfig.ValidName(name) {
				release()
				return nil, nil, errUnavailable
			}
			streams[name] = handler
			set.Servers[name] = agent.ToolCommand{Command: exe, Args: []string{"mcp", "proxy", "--session", dir, "--server", name}}
		}
	}
	if len(streams) > 0 {
		stop, err := startStreams(ctx, dir, streams, owner.Authorize)
		if err != nil {
			release()
			return nil, nil, err
		}
		clean := release
		release = func() { stop(); clean() }
	}
	data, _ := json.Marshal(r.Grant)
	err = os.WriteFile(filepath.Join(dir, "grant.json"), data, 0600)
	if err == nil && binary == "pi" {
		err = configurePi(b.Home, dir, set, env)
	}
	if err != nil {
		release()
		return nil, nil, err
	}
	if r.Delegate != nil {
		stop, err := startRelay(ctx, dir, *r.Delegate)
		if err != nil {
			release()
			return nil, nil, err
		}
		return set, func() { stop(); release() }, nil
	}
	return set, release, nil
}

func configurePi(home, dir string, set *agent.ToolSet, env []string) error {
	values := map[string]string{}
	for _, pair := range env {
		k, v, _ := strings.Cut(pair, "=")
		values[k] = v
	}
	original := values["PI_CODING_AGENT_DIR"]
	if original == "" {
		original = filepath.Join(values["HOME"], ".pi", "agent")
	}
	if !filepath.IsAbs(original) {
		return errors.New("Pi must have an absolute profile directory")
	}
	// Keep the user's auth in its original location. No settings, extensions,
	// project MCP configuration or other agent directories are copied.
	set.PiDir = filepath.Join(dir, "pi")
	set.SessionDir = values["PI_CODING_AGENT_SESSION_DIR"]
	if set.SessionDir == "" {
		set.SessionDir = filepath.Join(home, "pi-sessions")
	}
	if !filepath.IsAbs(set.SessionDir) {
		return errors.New("Pi sessions require an absolute path")
	}
	if err := os.Mkdir(set.PiDir, 0700); err != nil {
		return err
	}
	for _, name := range []string{"auth.json", "models.json"} {
		source := filepath.Join(original, name)
		if _, err := os.Stat(source); errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err := os.Symlink(source, filepath.Join(set.PiDir, name)); err != nil {
			return err
		}
	}
	// By default Pi offers MCP tools only to its codemode extension, which hive
	// does not load.
	type server struct {
		agent.ToolCommand
		Exposure string `json:"exposure"`
		Timeout  int    `json:"timeout,omitempty"` // seconds
	}
	servers := map[string]server{}
	for name, command := range set.Servers {
		servers[name] = server{ToolCommand: command, Exposure: "direct"}
	}
	// Hive's own tools wait for child agents and for answers of the user. After
	// Pi's default minute, a call could still run although Pi reported a failure.
	if own, ok := servers["hive"]; ok {
		own.Timeout = 3600
		servers["hive"] = own
	}
	data, _ := json.Marshal(map[string]any{"mcpServers": servers})
	return os.WriteFile(filepath.Join(set.PiDir, "mcp.json"), data, 0600)
}

func Read(dir string) (string, agent.Grant, error) {
	var g agent.Grant
	bad := errors.New("invalid or expired MCP session")
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || !strings.HasPrefix(filepath.Base(dir), "mcp-run-") {
		return "", g, bad
	}
	stat, err := os.Lstat(dir)
	if err != nil || !stat.IsDir() || stat.Mode().Perm()&0077 != 0 || stat.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return "", g, bad
	}
	f, err := os.OpenFile(filepath.Join(dir, "grant.json"), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", g, bad
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) || info.Size() > 4096 {
		return "", g, bad
	}
	data, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil || json.Unmarshal(data, &g) != nil || g.Run == "" || g.Secret == "" {
		return "", agent.Grant{}, bad
	}
	return filepath.Dir(dir), g, nil
}
