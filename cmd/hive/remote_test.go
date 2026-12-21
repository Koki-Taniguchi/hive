package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/infra/sysservice"
)

func TestRemoteAuthEnvironmentAndStatusCLI(t *testing.T) {
	home := t.TempDir()
	ctx := context.Background()

	var out bytes.Buffer
	if err := manageEnvironment(ctx, home, []string{"name", "mac-studio"}, &out); err != nil {
		t.Fatalf("env name set: %v", err)
	}
	out.Reset()
	if err := manageEnvironment(ctx, home, []string{"name"}, &out); err != nil || strings.TrimSpace(out.String()) != "mac-studio" {
		t.Fatalf("env name get: %q err=%v", out.String(), err)
	}

	// Pairing create -> list -> revoke.
	out.Reset()
	if err := managePair(ctx, home, []string{"--label", "laptop", "--level", "standard", "--scopes", "read,write"}, &out); err != nil {
		t.Fatalf("pair: %v", err)
	}
	if !strings.Contains(out.String(), "Code:") || !strings.Contains(out.String(), "/api/v1/pair/exchange") {
		t.Fatalf("unexpected pair output: %q", out.String())
	}
	pairLine, _, _ := strings.Cut(out.String(), "\n")
	pairID := strings.Fields(pairLine)[2]

	out.Reset()
	if err := manageAuth(ctx, home, []string{"pairing", "list"}, &out); err != nil || !strings.Contains(out.String(), pairID) {
		t.Fatalf("auth pairing list: %q err=%v", out.String(), err)
	}
	out.Reset()
	if err := manageAuth(ctx, home, []string{"pairing", "revoke", pairID}, &out); err != nil {
		t.Fatalf("auth pairing revoke: %v", err)
	}

	// Scoped token create -> session list -> revoke.
	out.Reset()
	if err := manageAuth(ctx, home, []string{"token", "create", "--label", "claude-ext", "--level", "read_only"}, &out); err != nil {
		t.Fatalf("token create: %v", err)
	}
	if !strings.Contains(out.String(), "hv_") {
		t.Fatalf("expected token in output: %q", out.String())
	}
	sessID := strings.Fields(strings.Split(out.String(), "\n")[0])[2]
	out.Reset()
	if err := manageAuth(ctx, home, []string{"session", "list"}, &out); err != nil || !strings.Contains(out.String(), sessID) {
		t.Fatalf("session list: %q err=%v", out.String(), err)
	}
	out.Reset()
	if err := manageAuth(ctx, home, []string{"session", "revoke", sessID}, &out); err != nil {
		t.Fatalf("session revoke: %v", err)
	}

	// Environment link add -> list -> revoke.
	out.Reset()
	if err := manageEnvironment(ctx, home, []string{
		"link", "add",
		"--name", "buildbox",
		"--url", "https://buildbox.tail.ts.net",
		"--token", "hv_secret",
		"--level", "read_only",
	}, &out); err != nil {
		t.Fatalf("link add: %v", err)
	}
	out.Reset()
	if err := manageEnvironment(ctx, home, []string{"link", "list"}, &out); err != nil || !strings.Contains(out.String(), "buildbox") {
		t.Fatalf("link list: %q err=%v", out.String(), err)
	}
	out.Reset()
	if err := manageEnvironment(ctx, home, []string{"link", "revoke", "buildbox"}, &out); err != nil {
		t.Fatalf("link revoke: %v", err)
	}

	// MCP URL and overall status.
	out.Reset()
	if err := printMCPURL(home, &out); err != nil || !strings.Contains(out.String(), "/mcp") {
		t.Fatalf("mcp url: %q err=%v", out.String(), err)
	}
	out.Reset()
	mgr := sysservice.Manager{
		OS:          "darwin",
		UserHomeDir: t.TempDir(),
		HomeDir:     home,
		Run:         func(context.Context, string, ...string) ([]byte, error) { return nil, nil },
	}
	if err := printOverallStatus(ctx, home, nil, mgr, &out); err != nil || !strings.Contains(out.String(), "mac-studio") {
		t.Fatalf("status: %q err=%v", out.String(), err)
	}
}
