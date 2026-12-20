package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/infra/ipc"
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
	sf := serveFlags{IPC: ipc.Settings{Profile: serverProfile()}}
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

// Compare configuration locations only, never send secrets or a client's
// environment to a server. Credentials can rotate in place without a restart.
func serverProfile() string {
	sum := sha256.New()
	for _, key := range []string{"HOME", "CODEX_HOME", "CLAUDE_CONFIG_DIR", "PI_CODING_AGENT_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME"} {
		fmt.Fprintf(sum, "%s=%s\x00", key, os.Getenv(key))
	}
	return hex.EncodeToString(sum.Sum(nil))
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

func sameProfile(ctx context.Context, server host.Executor) error {
	v, err := serverCommand(ctx, server, host.ServerStatus)
	if err != nil {
		return err
	}
	if v.Profile != serverProfile() {
		return errors.New("サーバーと CLI の設定先が異なります。HIVE_HOME を分けるか、作業終了後に hive serve stop で停止してください")
	}
	return nil
}

func controlServer(ctx context.Context, server host.Executor, op host.Op, out io.Writer) error {
	if server == nil {
		fmt.Fprintln(out, "hive server  停止中")
		return nil
	}
	v, err := serverCommand(ctx, server, op)
	if err != nil {
		return err
	}
	if op == host.Shutdown {
		fmt.Fprintf(out, "hive server  PID %d に停止を要求しました\n", v.PID)
		return nil
	}
	fmt.Fprintf(out, "hive server  PID %d  実行中 %d  キュー処理 %d  通信中 %d\n", v.PID, v.Running, v.Workers, v.Calls)
	if v.IdleSeconds > 0 {
		fmt.Fprintf(out, "自動停止までの待機時間  %s\n", time.Duration(v.IdleSeconds)*time.Second)
	}
	if v.Profile != serverProfile() {
		fmt.Fprintln(out, "この端末とは CLI の設定先が異なります")
	}
	return nil
}
