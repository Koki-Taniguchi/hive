package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestManageWebhooksCLI(t *testing.T) {
	home := t.TempDir()
	proj := t.TempDir()
	ctx := context.Background()
	stub := &stubHost{reply: "Handled webhook"}

	var out bytes.Buffer
	if err := manageWebhooks(ctx, home, []string{"list"}, stub, &out); err != nil {
		t.Fatalf("list empty: %v", err)
	}
	if !strings.Contains(out.String(), "No webhooks configured") {
		t.Fatalf("expected empty list message, got %q", out.String())
	}

	out.Reset()
	if err := manageWebhooks(ctx, home, []string{
		"add",
		"--name", "Deploy Hook",
		"--prompt", "Deploy {{event}}: {{ref}}",
		"--project", proj,
		"--filter", "ref:prefix:refs/heads/",
		"--rate-limit", "30",
	}, stub, &out); err != nil {
		t.Fatalf("add failed: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	fields := strings.Fields(lines[0])
	if len(fields) < 3 || fields[0] != "Created" {
		t.Fatalf("unexpected add output: %q", out.String())
	}
	id := fields[2]

	out.Reset()
	if err := manageWebhooks(ctx, home, []string{"show", id}, stub, &out); err != nil {
		t.Fatalf("show failed: %v", err)
	}
	if !strings.Contains(out.String(), "Deploy Hook") || !strings.Contains(out.String(), "--show-secret") {
		t.Fatalf("unexpected show output: %q", out.String())
	}

	out.Reset()
	if err := manageWebhooks(ctx, home, []string{"test", id, "--event", "push", "--payload", `{"ref":"refs/heads/main"}`}, stub, &out); err != nil {
		t.Fatalf("test delivery failed: %v", err)
	}
	if !strings.Contains(out.String(), "status=dispatched") {
		t.Fatalf("expected dispatched status, got %q", out.String())
	}

	out.Reset()
	if err := manageWebhooks(ctx, home, []string{"deliveries", id}, stub, &out); err != nil {
		t.Fatalf("deliveries failed: %v", err)
	}
	if !strings.Contains(out.String(), "dispatched") {
		t.Fatalf("expected delivery record, got %q", out.String())
	}

	out.Reset()
	if err := manageWebhooks(ctx, home, []string{"disable", id}, stub, &out); err != nil {
		t.Fatalf("disable failed: %v", err)
	}
	out.Reset()
	if err := manageWebhooks(ctx, home, []string{"enable", id}, stub, &out); err != nil {
		t.Fatalf("enable failed: %v", err)
	}
	out.Reset()
	if err := manageWebhooks(ctx, home, []string{"delete", id}, stub, &out); err != nil {
		t.Fatalf("delete failed: %v", err)
	}
}
