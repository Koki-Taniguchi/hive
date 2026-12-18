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
	cases := []string{`{"target":"claude/opus","task":"unit tests","worktree":true}`, `{"target":"agy","task":"one"}`, `{"target":"codex","task":" "}`, `{"task":"x"}`, `{"target":"codex","task":"x","path":"/tmp"}`}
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
	if len(b.got) != 1 || !b.got[0].Worktree || b.got[0].Target != "claude/opus" {
		t.Fatal(b.got)
	}
}
