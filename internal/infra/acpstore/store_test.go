package acpstore

import (
	"context"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/acpclient"
)

func TestACPStoreLifecycle(t *testing.T) {
	home := t.TempDir()
	store := NewStore(home)
	ctx := context.Background()

	// Add from built-in ACP Registry with version -> sets safe tools/<id>/<version> install dir.
	kiro, err := store.AddFromRegistry(ctx, "kiro", "", "3.0.0")
	if err != nil {
		t.Fatalf("AddFromRegistry(kiro): %v", err)
	}
	if !strings.HasSuffix(kiro.InstallDir, "/tools/kiro/3.0.0") {
		t.Fatalf("unexpected InstallDir: %q", kiro.InstallDir)
	}

	// Add custom local ACP agent without shell expansion.
	custom, err := store.Save(ctx, acpclient.AgentSpec{
		ID:      "my-acp",
		Name:    "My ACP Agent",
		Command: "/usr/local/bin/my-agent",
		Args:    []string{"--acp", "--stdio"},
	})
	if err != nil || custom.Source != acpclient.SourceCustom {
		t.Fatalf("Save custom: %+v err=%v", custom, err)
	}

	// Shell metacharacters in command are rejected (ACP-01).
	if _, err := store.Save(ctx, acpclient.AgentSpec{
		ID:      "bad",
		Name:    "Bad",
		Command: "sh -c 'evil'",
	}); err == nil {
		t.Fatal("expected shell command rejection")
	}

	all, err := store.List()
	if err != nil || len(all) != 2 {
		t.Fatalf("List() = (%d, %v), want 2", len(all), err)
	}
	if ok, err := store.Remove(ctx, "my-acp"); err != nil || !ok {
		t.Fatalf("Remove: ok=%v err=%v", ok, err)
	}
}
