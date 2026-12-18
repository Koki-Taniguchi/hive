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

func parseServer(args []string) (ipc.Settings, host.Op, error) {
	cfg, op, _, err := parseServerWithWebhook(args)
	return cfg, op, err
}

func parseServerWithWebhook(args []string) (ipc.Settings, host.Op, string, error) {
	cfg := ipc.Settings{Profile: serverProfile()}
	switch {
	case len(args) == 0:
		return cfg, "", "", nil
	case len(args) == 1 && args[0] == "status":
		return cfg, host.ServerStatus, "", nil
	case len(args) == 1 && args[0] == "stop":
		return cfg, host.Shutdown, "", nil
	}
	webhookListen := ""
	for i := 0; i < len(args); {
		switch args[i] {
		case "--idle-timeout":
			if i+1 >= len(args) {
				return cfg, "", "", errors.New("usage: hive serve [--idle-timeout 30m] [--webhook-listen 127.0.0.1:8787] | status | stop")
			}
			timeout, err := time.ParseDuration(args[i+1])
			if err != nil || timeout < time.Second || timeout%time.Second != 0 {
				return cfg, "", "", errors.New("usage: hive serve [--idle-timeout 30m] [--webhook-listen 127.0.0.1:8787] | status | stop")
			}
			cfg.Idle = timeout
			i += 2
		case "--webhook-listen":
			if i+1 >= len(args) || args[i+1] == "" {
				return cfg, "", "", errors.New("usage: hive serve [--idle-timeout 30m] [--webhook-listen 127.0.0.1:8787] | status | stop")
			}
			webhookListen = args[i+1]
			i += 2
		default:
			return cfg, "", "", errors.New("usage: hive serve [--idle-timeout 30m] [--webhook-listen 127.0.0.1:8787] | status | stop")
		}
	}
	return cfg, "", webhookListen, nil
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
