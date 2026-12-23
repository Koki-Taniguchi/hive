package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/host"
	managedinfra "github.com/Koki-Taniguchi/hive/internal/infra/managed"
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
		if s := invoke(t, 0, "serve", action); !strings.Contains(s, "stopped") {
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
	for _, s := range []string{"PID 42", "running 2", "queue workers 1", "1m0s", "configuration paths differ", "stop requested"} {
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
	if !strings.Contains(out.String(), "binary differs") {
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

func TestServerProfileIncludesExplicitManagedPolicy(t *testing.T) {
	w := setup(t)
	isolate(t, w)
	t.Setenv(managedinfra.EnvPolicyPath, "")

	// Unset HIVE_MANAGED_POLICY must preserve the legacy 6-key SHA-256 profile hash.
	sum := sha256.New()
	for _, key := range []string{"HOME", "CODEX_HOME", "CLAUDE_CONFIG_DIR", "PI_CODING_AGENT_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME"} {
		fmt.Fprintf(sum, "%s=%s\x00", key, os.Getenv(key))
	}
	legacyHash := hex.EncodeToString(sum.Sum(nil))
	if got := serverProfile(); got != legacyHash {
		t.Fatalf("unset policy profile = %q, want legacy hash %q", got, legacyHash)
	}

	// Whitespace-only HIVE_MANAGED_POLICY is treated as unset.
	t.Setenv(managedinfra.EnvPolicyPath, "   \t  ")
	if got := serverProfile(); got != legacyHash {
		t.Fatalf("whitespace policy profile = %q, want legacy hash %q", got, legacyHash)
	}

	// Client with an explicit policy path must fail closed against a server without one,
	// without disclosing the policy path in errors or status output.
	unsetServer := adminHost(func(context.Context, host.Request) (host.Response, error) {
		return host.Response{Server: &host.ServerInfo{PID: 77, Profile: legacyHash}}, nil
	})
	clientDir := t.TempDir()
	otherDir := t.TempDir()
	t.Chdir(clientDir)

	relPath := filepath.Join("sub", "secret-policy-file.json")
	absPath, err := filepath.Abs(relPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(managedinfra.EnvPolicyPath, "  "+relPath+"  ")
	relProfile := serverProfile()
	if len(relProfile) != 64 || relProfile == legacyHash {
		t.Fatalf("relative policy profile = %q (legacy=%q)", relProfile, legacyHash)
	}
	if err := sameProfile(t.Context(), unsetServer); err == nil {
		t.Fatal("expected fail-closed mismatch against unset-policy server")
	} else if strings.Contains(err.Error(), "secret-policy-file.json") || strings.Contains(err.Error(), absPath) {
		t.Fatalf("policy path disclosed in error: %v", err)
	}
	var out bytes.Buffer
	if err := controlServer(t.Context(), unsetServer, host.ServerStatus, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "configuration paths differ") {
		t.Fatalf("expected mismatch notice, got %q", out.String())
	}
	if strings.Contains(out.String(), "secret-policy-file.json") || strings.Contains(out.String(), absPath) || strings.Contains(out.String(), relProfile) {
		t.Fatalf("policy path or hash disclosed in status output: %q", out.String())
	}

	// Absolute path must produce the exact same profile as the relative path from clientDir.
	t.Setenv(managedinfra.EnvPolicyPath, absPath)
	if got := serverProfile(); got != relProfile {
		t.Fatalf("abs profile = %q, want %q", got, relProfile)
	}
	policyServer := adminHost(func(context.Context, host.Request) (host.Response, error) {
		return host.Response{Server: &host.ServerInfo{PID: 78, Profile: relProfile}}, nil
	})
	if err := sameProfile(t.Context(), policyServer); err != nil {
		t.Fatalf("same absolute policy path failed: %v", err)
	}

	// Same relative string from a different working directory must not match.
	t.Chdir(otherDir)
	t.Setenv(managedinfra.EnvPolicyPath, relPath)
	if err := sameProfile(t.Context(), policyServer); err == nil {
		t.Fatal("same relative policy path from another cwd unexpectedly matched")
	}

	// Empty server profile must fail closed.
	emptyServer := adminHost(func(context.Context, host.Request) (host.Response, error) {
		return host.Response{Server: &host.ServerInfo{PID: 79, Profile: ""}}, nil
	})
	if err := sameProfile(t.Context(), emptyServer); err == nil {
		t.Fatal("empty server profile unexpectedly matched")
	}
}

func TestServerProfilePreservesPolicySymlinkTraversal(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.MkdirAll("admin/sub", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("admin/sub", "link"); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"policy.json", "admin/policy.json"} {
		if err := os.WriteFile(file, []byte(`{"version":1}`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv(managedinfra.EnvPolicyPath, "policy.json")
	plain := serverProfile()
	for _, path := range []string{"link/../policy.json", dir + "/link/../policy.json"} {
		t.Setenv(managedinfra.EnvPolicyPath, path)
		resolved, err := managedPolicyPath()
		if err != nil || !filepath.IsAbs(resolved) || serverProfile() == plain {
			t.Fatalf("distinct policy paths must stay distinct: %q, %v", resolved, err)
		}
		got, err := os.Stat(resolved)
		want, wantErr := os.Stat("admin/policy.json")
		if err != nil || wantErr != nil || !os.SameFile(got, want) {
			t.Fatalf("server would open the wrong managed policy: %q", resolved)
		}
	}
}

func TestServeAndUpPinRelativeManagedPolicy(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{name: "serve", args: []string{"serve"}},
		{name: "up", args: []string{"up", "--listen", ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := setup(t)
			isolate(t, w)
			t.Setenv("HIVE_MODEL_AUTO_REFRESH", "0")

			root := t.TempDir()
			workDir := filepath.Join(root, "work")
			relPath := filepath.Join("configs", "policy.json")
			if err := os.MkdirAll(filepath.Join(workDir, "configs"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(workDir, relPath), []byte(`{"version":1,"allowed_providers":["codex"]}`), 0600); err != nil {
				t.Fatal(err)
			}
			t.Chdir(workDir)

			cwd, err := os.Getwd()
			if err != nil {
				t.Fatal(err)
			}
			wantAbs := filepath.Join(cwd, relPath)
			t.Setenv(managedinfra.EnvPolicyPath, "  "+relPath+"  ")

			called := false
			e := endpoints{serve: func(_ context.Context, dir string, _ tx.Locker, _ host.Executor) error {
				called = true
				if got := os.Getenv(managedinfra.EnvPolicyPath); got != wantAbs {
					t.Fatalf("%s = %q, want %q", managedinfra.EnvPolicyPath, got, wantAbs)
				}
				if err := checkProvider(dir, "codex"); err != nil {
					t.Fatalf("initial policy unexpectedly blocked codex: %v", err)
				}
				// Rename and replace the startup directory to confirm reloads follow the pinned absolute path.
				if err := os.Rename(cwd, filepath.Join(root, "work-old")); err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Join(cwd, "configs"), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(cwd, relPath), []byte(`{"version":1,"allowed_providers":["claude"]}`), 0600); err != nil {
					t.Fatal(err)
				}
				if err := checkProvider(dir, "codex"); err == nil {
					t.Fatal("reload still used policy from renamed startup directory")
				}
				if err := checkProvider(dir, "claude"); err != nil {
					t.Fatalf("reloaded policy unexpectedly blocked claude: %v", err)
				}
				return nil
			}}

			var out bytes.Buffer
			if code := e.run(t.Context(), tc.args, os.Stdin, &out, &out); code != 0 {
				t.Fatalf("%v returned %d: %s", tc.args, code, out.String())
			}
			if !called {
				t.Fatal("serve hook was not called")
			}
		})
	}

	t.Run("fail_closed_on_resolve_and_setenv_errors", func(t *testing.T) {
		if err := pinManagedPolicyPathWith(
			func() (string, error) { return "", errors.New("getwd /secret-dir/secret-policy.json failed") },
			func(string, string) error { t.Fatal("setenv called after resolve error"); return nil },
		); err == nil || err.Error() != "cannot resolve managed policy path" {
			t.Fatalf("resolve error = %v", err)
		}
		if err := pinManagedPolicyPathWith(
			func() (string, error) { return "/secret-dir/secret-policy.json", nil },
			func(string, string) error { return errors.New("setenv /secret-dir/secret-policy.json failed") },
		); err == nil || err.Error() != "cannot set managed policy path" {
			t.Fatalf("setenv error = %v", err)
		}
		if err := pinManagedPolicyPathWith(
			func() (string, error) { return "", nil },
			func(string, string) error { t.Fatal("setenv called for unset policy"); return nil },
		); err != nil {
			t.Fatalf("unset policy error = %v", err)
		}
	})
}
