package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestManageACPProvidersCLI(t *testing.T) {
	home := t.TempDir()
	ctx := context.Background()
	var out bytes.Buffer

	if err := manageACPProviders(ctx, home, []string{"registry"}, &out); err != nil {
		t.Fatalf("registry: %v", err)
	}
	if !strings.Contains(out.String(), "kiro") || !strings.Contains(out.String(), "opencode") {
		t.Fatalf("unexpected registry output: %q", out.String())
	}

	out.Reset()
	if err := manageACPProviders(ctx, home, []string{"add", "--from-registry", "kiro"}, &out); err != nil {
		t.Fatalf("add from registry: %v", err)
	}

	out.Reset()
	if err := manageACPProviders(ctx, home, []string{
		"add", "--id", "local-acp", "--name", "Local ACP", "--command", "/usr/local/bin/my-acp", "--arg", "acp",
	}, &out); err != nil {
		t.Fatalf("add custom: %v", err)
	}

	out.Reset()
	if err := manageACPProviders(ctx, home, []string{"list"}, &out); err != nil || !strings.Contains(out.String(), "local-acp") || !strings.Contains(out.String(), "kiro") {
		t.Fatalf("list: %q err=%v", out.String(), err)
	}

	out.Reset()
	if err := manageACPProviders(ctx, home, []string{"remove", "local-acp"}, &out); err != nil {
		t.Fatalf("remove: %v", err)
	}
}
