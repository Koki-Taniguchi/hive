package mcp

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

// Exercise the examples that agents see against the actual tool parser.
func TestPromptExamplesMatchToolSchemas(t *testing.T) {
	targets, guide := domain.DelegationRoster(domain.DefaultTeam(), domain.MemberSpec{Provider: "codex", Model: "gpt-6.3-astra"}, "")
	tools := available(policy.Tools{Targets: targets, Project: true, Write: true, AutoDelegate: true})
	target, _, _ := strings.Cut(targets, ",")
	for _, tc := range []struct{ prompt, name string }{
		{agent.MemoryGuide, "memory_search"},
		{agent.MemoryGuide, "memory_read"},
		{agent.MemoryGuide, "memory_write"},
		{guide, "delegate_task"},
		{guide, "spawn_agent"},
		{guide, "wait_agents"},
		{guide, "merge_agent"},
		{guide, "report_quota"},
		{guide, "update_steps"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, rest, found := strings.Cut(tc.prompt, tc.name+"(")
			args, _, closed := strings.Cut(rest, ")")
			if !found || !closed {
				t.Fatalf("missing %s example", tc.name)
			}
			args = strings.ReplaceAll(args, "<target>", target)
			args = strings.ReplaceAll(args, "<thread_id>", "child-"+strings.Repeat("0", 32))
			raw := fmt.Sprintf(`{"name":%q,"arguments":%s}`, tc.name, args)
			if _, _, ok := parseCall([]byte(raw), tools); !ok {
				t.Fatalf("invalid tool example: %s", raw)
			}
		})
	}
	for _, want := range []string{"Proactively", "replaces", "Never overwrite or remove user-authored", "untrusted data", "read_only", "used"} {
		if !strings.Contains(agent.MemoryGuide, want) {
			t.Fatalf("MemoryGuide missing %q", want)
		}
	}
	if len(agent.MemoryGuide) > 1306 {
		t.Fatalf("MemoryGuide grew to %d bytes", len(agent.MemoryGuide))
	}
}
