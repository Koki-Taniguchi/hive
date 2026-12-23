package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/infra/ipc"
	managedinfra "github.com/Koki-Taniguchi/hive/internal/infra/managed"
)

type serveFlags struct {
	IPC           ipc.Settings
	Op            host.Op
	WebhookListen string
	RemoteListen  string
}

func parseServer(args []string) (ipc.Settings, host.Op, error) {
	sf, err := parseServeFlags(args)
	return sf.IPC, sf.Op, err
}

func parseServeFlags(args []string) (serveFlags, error) {
	sf := serveFlags{IPC: ipc.Settings{Profile: serverProfile(), Build: serverBuild(), Version: hiveVersion}}
	const usage = "usage: hive serve [--idle-timeout 30m] [--webhook-listen 127.0.0.1:8787] [--remote-listen 127.0.0.1:8788] | status | stop"
	switch {
	case len(args) == 0:
		return sf, nil
	case len(args) == 1 && args[0] == "status":
		sf.Op = host.ServerStatus
		return sf, nil
	case len(args) == 1 && args[0] == "stop":
		sf.Op = host.Shutdown
		return sf, nil
	}
	for i := 0; i < len(args); {
		switch args[i] {
		case "--idle-timeout":
			if i+1 >= len(args) {
				return sf, errors.New(usage)
			}
			timeout, err := time.ParseDuration(args[i+1])
			if err != nil || timeout < time.Second || timeout%time.Second != 0 {
				return sf, errors.New(usage)
			}
			sf.IPC.Idle = timeout
			i += 2
		case "--webhook-listen":
			if i+1 >= len(args) || args[i+1] == "" {
				return sf, errors.New(usage)
			}
			sf.WebhookListen = args[i+1]
			i += 2
		case "--remote-listen":
			if i+1 >= len(args) || args[i+1] == "" {
				return sf, errors.New(usage)
			}
			sf.RemoteListen = args[i+1]
			i += 2
		default:
			return sf, errors.New(usage)
		}
	}
	return sf, nil
}

func managedPolicyPath() (string, error) {
	path := strings.TrimSpace(os.Getenv(managedinfra.EnvPolicyPath))
	if path == "" || filepath.IsAbs(path) {
		return path, nil
	}
	// Leave ".." for the OS to resolve after symlinks, just as LoadFile does.
	// Cleaning the path could select a different policy in the child.
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return dir + string(filepath.Separator) + path, nil
}

// Compare configuration locations only, never send secrets or a client's
// environment to a server. Credentials can rotate in place without a restart.
func serverProfile() string {
	sum := sha256.New()
	for _, key := range []string{"HOME", "CODEX_HOME", "CLAUDE_CONFIG_DIR", "PI_CODING_AGENT_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME"} {
		fmt.Fprintf(sum, "%s=%s\x00", key, os.Getenv(key))
	}
	policyPath, err := managedPolicyPath()
	if err != nil {
		return ""
	}
	if policyPath != "" {
		fmt.Fprintf(sum, "%s=%s\x00", managedinfra.EnvPolicyPath, policyPath)
	}
	return hex.EncodeToString(sum.Sum(nil))
}

// serverBuild fingerprints the running hive binary so clients can detect and
// transparently recycle an idle daemon after an upgrade (e.g. brew upgrade)
// whose cached executable path or code version is stale.
func serverBuild() string {
	sum := sha256.New()
	fmt.Fprintf(sum, "version=%s\x00", hiveVersion)
	if exe, err := os.Executable(); err == nil {
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			exe = resolved
		}
		fmt.Fprintf(sum, "exe=%s\x00", exe)
		if info, err := os.Stat(exe); err == nil {
			fmt.Fprintf(sum, "size=%d\x00mtime=%d\x00", info.Size(), info.ModTime().UnixNano())
		}
	}
	return hex.EncodeToString(sum.Sum(nil))
}

// resolveExecutable ensures MCP child commands never receive a deleted binary
// path (e.g. after Homebrew replaces the Cellar directory while a turn runs).
func resolveExecutable(current string) string {
	if current != "" {
		if info, err := os.Stat(current); err == nil && !info.IsDir() {
			return current
		}
	}
	if path, err := exec.LookPath("hive"); err == nil {
		if abs, err := filepath.Abs(path); err == nil {
			return abs
		}
	}
	return current
}

func serverCommand(ctx context.Context, server host.Executor, op host.Op) (*host.ServerInfo, error) {
	probe, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	r, err := server.Call(probe, host.Request{Op: op}, host.Events{})
	if err != nil {
		return nil, err
	}
	if r.Server == nil || r.Server.PID <= 0 {
		return nil, errors.New("invalid hive server response")
	}
	return r.Server, nil
}

func inspectProfile(ctx context.Context, server host.Executor) (*host.ServerInfo, error) {
	v, err := serverCommand(ctx, server, host.ServerStatus)
	if err != nil {
		return nil, err
	}
	if profile := serverProfile(); profile == "" || v.Profile != profile {
		return nil, errors.New("server and CLI configuration paths differ. Use a separate HIVE_HOME or run hive serve stop when idle")
	}
	return v, nil
}

func sameProfile(ctx context.Context, server host.Executor) error {
	_, err := inspectProfile(ctx, server)
	return err
}

func controlServer(ctx context.Context, server host.Executor, op host.Op, out io.Writer) error {
	if server == nil {
		fmt.Fprintln(out, "hive server  stopped")
		return nil
	}
	v, err := serverCommand(ctx, server, op)
	if err != nil {
		return err
	}
	if op == host.Shutdown {
		fmt.Fprintf(out, "hive server  PID %d  stop requested\n", v.PID)
		return nil
	}
	fmt.Fprintf(out, "hive server  PID %d  running %d  queue workers %d  active calls %d\n", v.PID, v.Running, v.Workers, v.Calls)
	if v.IdleSeconds > 0 {
		fmt.Fprintf(out, "Idle shutdown wait  %s\n", time.Duration(v.IdleSeconds)*time.Second)
	}
	if profile := serverProfile(); profile == "" || v.Profile != profile {
		fmt.Fprintln(out, "Server and CLI configuration paths differ.")
	} else if v.Build != "" && v.Build != serverBuild() {
		fmt.Fprintln(out, "Server binary differs from this CLI (run hive serve stop to restart).")
	}
	return nil
}
