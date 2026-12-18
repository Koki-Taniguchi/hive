package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/infra/journal"
	"github.com/Koki-Taniguchi/hive/internal/infra/mcpdir"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// The actual MCP process must ask the parent for approval. A second OS
// process speaks the provider protocol without real accounts or network I/O.
func TestDelegationBetweenProcesses(t *testing.T) {
	w := setup(t)
	isolate(t, w)
	home, exe := os.Getenv("HIVE_HOME"), filepath.Join(w.bin, "hive")
	db, err := journal.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := localService(db, home, exe)
	registry := s.Agents
	var count atomic.Int32
	s.Agents = toolDriver(func(ctx context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
		if r.Key != "root" {
			c, err := registry.Resolve("codex", "")
			if err != nil {
				return agent.Result{}, err
			}
			return c.Driver.Run(ctx, r, h)
		}
		set, release, err := (mcpdir.Binder{Home: home, Executable: exe}).Bind(ctx, r, "claude", nil)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		data := strings.Join([]string{
			`{"jsonrpc":"2.0","method":"initialize","id":1,"params":{"protocolVersion":"2025-11-25"}}`,
			`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
			`{"jsonrpc":"2.0","method":"tools/list","id":2}`,
			`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"delegate_task","arguments":{"target":"codex","task":"review"}}}`,
			`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"delegate_task","arguments":{"target":"codex","task":"rejected"}}}`,
		}, "\n") + "\n"
		result := w.run(t, data, 0, set.Servers["hive"].Args...)
		if !strings.Contains(result, "echo review") || !strings.Contains(result, "child-") || strings.Count(result, `"isError":true`) != 1 || strings.Contains(result, "native-") || strings.Contains(result, r.Grant.Secret) {
			t.Fatal(result)
		}
		return agent.Result{Text: "complete"}, nil
	})
	in := usecase.Submit{Project: w.dir, Key: "root", Text: "ask @codex for review", Provider: "claude", Delegate: true}
	_, err = s.Send(t.Context(), in, agent.Hooks{Confirm: func(a agent.Approval) agent.Decision {
		count.Add(1)
		return agent.Decision{Allow: a.Run == "root" && strings.HasPrefix(a.Action, "delegate_task codex") && strings.HasSuffix(a.Details, "\nreview")}
	}})
	if err != nil || count.Load() != 2 {
		t.Fatal(err, count.Load())
	}
	rows, err := s.List(t.Context())
	if err != nil || len(rows) != 2 {
		t.Fatal(rows, err)
	}
	if files, _ := filepath.Glob(filepath.Join(home, "mcp-run-*")); len(files) > 0 {
		t.Fatal(files)
	}
}
