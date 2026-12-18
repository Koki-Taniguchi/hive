package mcp

import (
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"strings"
	"testing"
)

func TestDelegateSchemaFollowsGrant(t *testing.T) {
	b := &backend{access: policy.Tools{Enabled: true, Targets: "claude/opus,codex"}}
	v := transcript(t, b, hello, ready, list)
	if !strings.Contains(v[1], "delegate_task") || !strings.Contains(v[1], "claude/opus") {
		t.Fatal(v)
	}
	cases := []string{`{"target":"claude/opus","task":"unit tests","worktree":true,"effort":"high"}`, `{"target":"agy","task":"one"}`, `{"target":"codex","task":" "}`, `{"task":"x"}`, `{"target":"codex","task":"x","path":"/tmp"}`}
	for i, a := range cases {
		raw := `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"delegate_task","arguments":` + a + `}}`
		replies := transcript(t, b, hello, ready, raw)
		if (i > 0) != strings.Contains(replies[1], "-32602") {
			t.Fatal(a, replies)
		}
		b.access.Targets = ""
		if !strings.Contains(transcript(t, b, hello, ready, raw)[1], "-32602") {
			t.Fatal(a)
		}
		b.access.Targets = "claude/opus,codex"
	}
	if len(b.got) != 1 || !b.got[0].Worktree || b.got[0].Target != "claude/opus" || b.got[0].Effort != policy.EffortHigh {
		t.Fatal(b.got)
	}
	// spawn_agent and wait_agents follow the same Targets grant.
	spawnRaw := `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"spawn_agent","arguments":{"target":"codex","task":"audit","effort":"xhigh"}}}`
	waitRaw := `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"wait_agents","arguments":{"threads":["child-1"]}}}`
	if rep := transcript(t, b, hello, ready, spawnRaw, waitRaw); strings.Contains(rep[1], "-32602") || strings.Contains(rep[2], "-32602") {
		t.Fatal(rep)
	}
	if len(b.got) != 3 || b.got[1].Effort != policy.EffortXHigh || len(b.got[2].Threads) != 1 || b.got[2].Threads[0] != "child-1" {
		t.Fatal(b.got)
	}
}
