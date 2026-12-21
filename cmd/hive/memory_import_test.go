package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	memimportinfra "github.com/Koki-Taniguchi/hive/internal/infra/memimport"
)

type stubMemHost func(ctx context.Context, q host.Request, ev host.Events) (host.Response, error)

func (s stubMemHost) Call(ctx context.Context, q host.Request, ev host.Events) (host.Response, error) {
	return s(ctx, q, ev)
}

func TestManageMemoryImportCLI(t *testing.T) {
	var helpBuf bytes.Buffer
	if err := manageMemoryImport(context.Background(), []string{"--help"}, nil, &helpBuf); err != nil {
		t.Fatalf("--help failed: %v", err)
	}
	if !strings.Contains(helpBuf.String(), "hive memory import") {
		t.Fatalf("unexpected help text: %s", helpBuf.String())
	}

	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	project := filepath.Join(homeDir, "repo")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "go.mod"), []byte("module example.com/repo\ngo 1.27.5\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "CLAUDE.md"), []byte("## Rules\nKeep go.mod free of external dependencies.\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	mem := domain.Memory{Project: project, Revision: 0, Notes: map[string]string{}}
	api := stubMemHost(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		switch q.Op {
		case host.Notes:
			cp := mem.Clone()
			return host.Response{Memory: &cp}, nil
		case host.EditNote:
			mem.Revision++
			mem.Notes[q.Name] = *q.Value
			return host.Response{}, nil
		}
		return host.Response{}, nil
	})

	var out bytes.Buffer
	if err := manageMemoryImport(context.Background(), []string{"--project", project, "--provider", "claude", "--no-llm", "--json"}, api, &out); err != nil {
		t.Fatalf("manageMemoryImport failed: %v", err)
	}
	var sum memimportinfra.Summary
	if err := json.Unmarshal(out.Bytes(), &sum); err != nil {
		t.Fatalf("invalid JSON summary: %v\n%s", err, out.String())
	}
	if len(sum.Saved) != 1 || len(mem.Notes) != 1 {
		t.Fatalf("expected 1 saved note, got summary=%+v notes=%+v", sum, mem.Notes)
	}

	if err := manageMemoryImport(context.Background(), []string{"extra-arg"}, api, &out); err == nil {
		t.Fatal("expected error for positional argument")
	}
}
