package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/infra/journal"
	"github.com/Koki-Taniguchi/hive/internal/infra/mcpdir"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

type quotaDriver struct{ toolDriver }

func (d quotaDriver) Resolve(name, model string) (agent.Connection, error) {
	c, err := d.toolDriver.Resolve(name, model)
	c.Target.Profile, c.Target.Model = "test", model
	return c, err
}

// Exercise the real stdio MCP server and its journal, without relying on
// model output, network access or a particular provider warning string.
func TestSupervisorReportsQuotaThroughMCP(t *testing.T) {
	w := setup(t)
	isolate(t, w)
	home, exe := os.Getenv("HIVE_HOME"), filepath.Join(w.bin, "hive")
	db, err := journal.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := localService(db, home, exe)
	hits := 0
	const providerModel = "agy/gemini-4-neon-high"
	s.Agents = quotaDriver{func(ctx context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
		if r.Key != "root" {
			hits++
			return agent.Result{Text: "本日使える残量がありません。"}, nil
		}
		child, err := (*r.Delegate)(ctx, agent.ToolInput{Target: providerModel, Task: "review"})
		if err != nil || child.Thread == "" {
			t.Fatal(err, child)
		}
		set, release, err := (mcpdir.Binder{Home: home, Executable: exe}).Bind(ctx, r, "claude", nil)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		in := strings.Join([]string{
			`{"jsonrpc":"2.0","method":"initialize","id":1,"params":{"protocolVersion":"2025-11-25"}}`,
			`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
			`{"jsonrpc":"2.0","method":"tools/list","id":2}`,
			fmt.Sprintf(`{"jsonrpc":"2.0","method":"tools/call","id":3,"params":{"name":"report_quota","arguments":{"thread":%q,"kind":"usage_limit"}}}`, child.Thread),
			fmt.Sprintf(`{"jsonrpc":"2.0","method":"tools/call","id":4,"params":{"name":"report_quota","arguments":{"thread":%q,"kind":"rate_limit","target":"codex"}}}`, child.Thread),
		}, "\n") + "\n"
		raw := w.run(t, in, 0, set.Servers["hive"].Args...)
		for _, want := range []string{`"name":"report_quota"`, `"isError":false`, `"code":-32602`, "inferred", "until"} {
			if !strings.Contains(raw, want) {
				t.Fatal(want, raw)
			}
		}
		if blocked, err := (*r.Delegate)(ctx, agent.ToolInput{Target: providerModel, Task: "additional review"}); err != nil || blocked.Limit != agent.UsageLimit || hits != 1 {
			t.Fatal("delegation after limit", err, hits)
		}
		return agent.Result{Text: "complete"}, nil
	}}
	in := usecase.Submit{Project: w.dir, Key: "root", Text: "review", Provider: "claude", Delegate: true, AutoDelegate: true, DelegateTargets: providerModel}
	if _, err := s.Send(t.Context(), in, agent.Hooks{}); err != nil {
		t.Fatal(err)
	}
	rows, err := s.CheckUsage(t.Context(), "agy", false)
	if err != nil || len(rows) != 1 || len(rows[0].Pauses) != 1 || !rows[0].Pauses[0].Inferred {
		t.Fatal(rows, err)
	}
}
