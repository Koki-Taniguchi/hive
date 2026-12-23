package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/host"
	managedinfra "github.com/Koki-Taniguchi/hive/internal/infra/managed"
)

// Reserve a child exit code for a known bind failure before any client
// could possibly have submitted work. No other failure permits fallback.
const noSocketExit = 69

var errNoSocket = errors.New("cannot create Unix socket; running directly in this terminal without background sends or queue execution")

func bindUnavailable(err error) bool {
	op, ok := errors.AsType[*net.OpError](err)
	if !ok || op.Op != "listen" || op.Net != "unix" {
		return false
	}
	return errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.ENAMETOOLONG) || errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.EAFNOSUPPORT)
}

// The server has its own session and no terminal descriptors. In particular
// a parent pipeline must see EOF as soon as its client exits.
func background(dir string) (<-chan error, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return launchServer(exe, dir)
}

func launchServer(exe, dir string) (<-chan error, error) {
	policyPath, err := managedPolicyPath()
	if err != nil {
		return nil, errors.New("cannot resolve managed policy path")
	}
	cmd := exec.Command(exe, "serve", "--idle-timeout", "30m")
	cmd.Args[0] = "hive"
	cmd.Dir = dir
	// Resolve the policy before switching to the server working directory.
	if policyPath != "" {
		cmd.Env = append(cmd.Environ(), managedinfra.EnvPolicyPath+"="+policyPath)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	return exited, nil
}

type bootstrap struct {
	dir     string
	locks   tx.Locker
	connect func(string) (host.Executor, error)
	start   func(string) (<-chan error, error)
	build   string
	// stale reports a server that is too busy to be replaced by this build.
	stale func(host.ServerInfo)
}

const startupRetry = 25 * time.Millisecond

// Hold the startup lease only until the new server authenticates. The
// lifetime lease belongs to the child. Never signal an unknown PID.
func (b bootstrap) ready(ctx context.Context) (host.Executor, error) {
	deadline, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for {
		release, ok, err := b.locks.TryThreadLock(deadline, "@launch")
		if err != nil {
			return nil, err
		}
		if ok {
			defer release()
			return b.acquire(deadline)
		}
		select {
		case <-deadline.Done():
			return nil, deadline.Err()
		case <-time.After(startupRetry):
		}
	}
}

func (b bootstrap) acquire(ctx context.Context) (host.Executor, error) {
	// Probe the lifetime lock once, before spawning. Polling that lock
	// while the child binds could prevent it from acquiring its own lease.
	release, available, err := b.locks.TryThreadLock(ctx, "@server")
	if err != nil {
		return nil, err
	}
	var exited <-chan error
	if available {
		// Validate an existing endpoint before launching a detached process.
		// The child still checks the path itself when binding. The parent's
		// lifetime lease must be released before the child can take it.
		_, probeErr := b.connect(b.dir)
		release()
		if fatalEndpointError(probeErr) {
			return nil, probeErr
		}
		exited, err = b.start(b.dir)
		if err != nil {
			return nil, err
		}
	}
	restarted := false
	for {
		server, err := b.connect(b.dir)
		if err == nil && server != nil {
			info, checkErr := inspectProfile(ctx, server)
			if checkErr == nil {
				if b.build != "" && info.Build != b.build && !restarted {
					restarted = true
					if _, stopErr := serverCommand(ctx, server, host.Shutdown); stopErr == nil {
						exited, err = b.waitAndStart(ctx)
						if err != nil {
							return nil, err
						}
						continue
					}
					if b.stale != nil {
						b.stale(*info)
					}
				}
				return server, nil
			}
			err = checkErr
		}
		if fatalEndpointError(err) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case cause := <-exited:
			if e, ok := errors.AsType[*exec.ExitError](cause); ok && e.ExitCode() == noSocketExit {
				return nil, errNoSocket
			}
			return nil, fmt.Errorf("failed to start server (%v); run hive serve for details, or HIVE_NO_SERVER=1 hive to run directly", cause)
		case <-time.After(startupRetry):
		}
	}
}

func (b bootstrap) waitAndStart(ctx context.Context) (<-chan error, error) {
	for {
		release, ok, err := b.locks.TryThreadLock(ctx, "@server")
		if err != nil {
			return nil, err
		}
		if ok {
			release()
			return b.start(b.dir)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(startupRetry):
		}
	}
}

func fatalEndpointError(err error) bool {
	return err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ECONNREFUSED)
}

// Resolve afresh when a long idle REPL returns to an expired endpoint.
// Only status probes are retried. A user command crosses the wire once.
type persistentClient struct{ bootstrap }

func (b bootstrap) open(ctx context.Context) (host.Executor, error) {
	if _, err := b.ready(ctx); err != nil {
		return nil, err
	}
	b.stale = nil // later calls run while the composer owns the screen
	return persistentClient{b}, nil
}

func (c persistentClient) Call(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
	// A timer must never relaunch a stopped server or recycle a different
	// build. An explicit command can still bring the server back as usual.
	if q.Op == host.CheckModels && !q.Refresh || (q.Op == host.Usage || q.Op == host.Prepare) && q.Background {
		peer, err := c.connect(c.dir)
		if err != nil || peer == nil {
			return host.Response{}, err
		}
		if err := sameProfile(ctx, peer); err != nil {
			return host.Response{}, err
		}
		return peer.Call(ctx, q, h)
	}
	peer, err := c.ready(ctx)
	if err != nil {
		return host.Response{}, err
	}
	return peer.Call(ctx, q, h)
}
