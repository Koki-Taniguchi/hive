package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/host"
)

type adminHost func(context.Context, host.Request) (host.Response, error)

func (f adminHost) Call(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
	return f(ctx, q)
}

func TestServerOptionsAndConfiguration(t *testing.T) {
	w := setup(t)
	isolate(t, w)
	for _, args := range [][]string{{"serve", "--idle-timeout", "0"}, {"serve", "--idle-timeout", "1.5s"}, {"serve", "--idle-timeout", "100ms"}, {"serve", "--idle-timeout", "-1s"}, {"serve", "--idle-timeout"}, {"serve", "stop", "extra"}} {
		if s := invoke(t, 1, args...); !strings.Contains(s, "usage:") {
			t.Fatal(s)
		}
	}
	for _, action := range []string{"status", "stop"} {
		if s := invoke(t, 0, "serve", action); !strings.Contains(s, "停止中") {
			t.Fatal(s)
		}
	}
	cfg, op, err := parseServer([]string{"--idle-timeout", "30m"})
	if err != nil || op != "" || cfg.Idle != 30*time.Minute || cfg.Profile != serverProfile() || len(cfg.Profile) != 64 || cfg.Version != hiveVersion {
		t.Fatal(cfg, op, err)
	}
	v := host.ServerInfo{PID: 42, Profile: cfg.Profile, IdleSeconds: 60, Running: 2, Workers: 1}
	peer := adminHost(func(ctx context.Context, q host.Request) (host.Response, error) {
		if _, ok := ctx.Deadline(); !ok || q.Op != host.ServerStatus && q.Op != host.Shutdown {
			t.Error(q)
		}
		return host.Response{Server: &v}, nil
	})
	if err = sameProfile(t.Context(), peer); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", "/import/only")
	if err = sameProfile(t.Context(), peer); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", "/private/profile-name")
	if err = sameProfile(t.Context(), peer); err == nil || !strings.Contains(err.Error(), "HIVE_HOME") {
		t.Fatal(err)
	}
	for _, key := range []string{"HOME", "CLAUDE_CONFIG_DIR", "PI_CODING_AGENT_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME"} {
		before := serverProfile()
		t.Setenv(key, "/changed/")
		if before == serverProfile() {
			t.Errorf("%s is ignored", key)
		}
	}
	var out bytes.Buffer
	if err = controlServer(t.Context(), peer, host.ServerStatus, &out); err != nil {
		t.Fatal(err)
	}
	if err = controlServer(t.Context(), peer, host.Shutdown, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "profile-name") || strings.Contains(out.String(), cfg.Profile) {
		t.Fatal("location disclosed")
	}
	for _, s := range []string{"PID 42", "実行中 2", "キュー処理 1", "1m0s", "異なり", "停止を要求"} {
		if !strings.Contains(out.String(), s) {
			t.Fatal(out.String())
		}
	}

	// Build mismatch warning and executable fallback resolution.
	if b := serverBuild(); len(b) != 64 {
		t.Fatalf("serverBuild = %q", b)
	}
	stalePeer := adminHost(func(context.Context, host.Request) (host.Response, error) {
		return host.Response{Server: &host.ServerInfo{PID: 99, Profile: serverProfile(), Build: "old-build"}}, nil
	})
	out.Reset()
	if err = controlServer(t.Context(), stalePeer, host.ServerStatus, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "バイナリ") {
		t.Fatalf("expected binary mismatch notice, got %q", out.String())
	}
	binDir := t.TempDir()
	fakeHive := binDir + "/hive"
	if err := os.WriteFile(fakeHive, []byte("#!/bin/sh\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if got := resolveExecutable(fakeHive); got != fakeHive {
		t.Fatalf("existing executable = %q, want %q", got, fakeHive)
	}
	t.Setenv("PATH", binDir)
	if got := resolveExecutable(binDir + "/deleted-hive"); got != fakeHive {
		t.Fatalf("fallback executable = %q, want %q", got, fakeHive)
	}
}

func TestServerCommandFailsClosed(t *testing.T) {
	w := setup(t)
	isolate(t, w)
	var b bytes.Buffer
	for _, fault := range []error{os.ErrClosed, nil} {
		peer := adminHost(func(context.Context, host.Request) (host.Response, error) { return host.Response{}, fault })
		if err := sameProfile(t.Context(), peer); err == nil {
			t.Fatal("invalid status")
		}
		e := endpoints{connect: func(string) (host.Executor, error) { return peer, nil }}
		if e.run(t.Context(), []string{"serve", "stop"}, os.Stdin, &b, &b) != 1 || b.Len() == 0 {
			t.Fatal(b.String())
		}
		if fault != nil {
			if err := controlServer(t.Context(), peer, host.Shutdown, &b); !errors.Is(err, fault) {
				t.Fatal(err)
			}
		}
	}
}
