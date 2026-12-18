package provider

import (
	"slices"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

func TestEffortPropagatesAcrossAllProviders(t *testing.T) {
	// Invalid effort is rejected before launching any CLI.
	for _, name := range []string{"claude", "codex", "agy", "pi"} {
		f := script("")
		c, _ := New(f, nil).Resolve(name, "")
		r := request()
		r.Effort = "invalid"
		if _, err := c.Driver.Run(t.Context(), r, agent.Hooks{}); err == nil || f.calls != 0 {
			t.Fatalf("%s accepted invalid effort: err=%v calls=%d", name, err, f.calls)
		}
	}

	// Claude passes --effort <level>.
	cArgs := claudeArgs(agent.Request{Model: "opus", Effort: policy.EffortXHigh})
	if i := slices.Index(cArgs, "--effort"); i < 0 || cArgs[i+1] != "xhigh" {
		t.Fatalf("claudeArgs missing --effort xhigh: %v", cArgs)
	}

	// Pi passes --thinking <level>.
	pArgs := piArgs(agent.Request{Model: "deepseek/deepseek-chat", Effort: policy.EffortLow})
	if i := slices.Index(pArgs, "--thinking"); i < 0 || pArgs[i+1] != "low" {
		t.Fatalf("piArgs missing --thinking low: %v", pArgs)
	}

	// Antigravity maps effort suffixes onto model IDs.
	for _, tc := range []struct {
		model  string
		effort policy.Effort
		want   string
	}{
		{"gemini-4-neon-high", policy.EffortXHigh, "gemini-4-neon-xhigh"},
		{"gemini-4-neon-high", policy.EffortMax, "gemini-4-neon-xhigh"},
		{"gemini-4-hydrogen-high", policy.EffortLow, "gemini-4-hydrogen-low"},
		{"gemini-pro-orchestrator-neon", policy.EffortHigh, "gemini-pro-orchestrator-neon"},
		{"gemini-4-neon-high", "", "gemini-4-neon-high"},
		{"", policy.EffortHigh, ""},
	} {
		if got := agyModelWithEffort(tc.model, tc.effort); got != tc.want {
			t.Errorf("agyModelWithEffort(%q, %q) = %q, want %q", tc.model, tc.effort, got, tc.want)
		}
	}

	// Codex sends effort on turn/start (mapping max -> xhigh).
	for _, tc := range []struct {
		effort policy.Effort
		want   string
	}{
		{policy.EffortHigh, "high"},
		{policy.EffortMax, "xhigh"},
	} {
		f := script(`{"id":1,"result":{"userAgent":"test"}}
		{"id":2,"result":{"thread":{"id":"t","ephemeral":true},"sandbox":{"type":"readOnly","networkAccess":false},"approvalPolicy":"on-request","approvalsReviewer":"user"}}
		{"id":3,"result":{"turn":{"id":"ok"}}}
		{"method":"turn/completed","params":{"threadId":"t","turn":{"id":"ok","status":"completed"}}}`)
		c, _ := New(f, nil).Resolve("codex", "gpt-6.3-astra")
		r := request()
		r.Effort = tc.effort
		if _, err := c.Driver.Run(t.Context(), r, agent.Hooks{}); err != nil {
			t.Fatal(err)
		}
		params := f.sent[3]["params"].(object)
		if params["effort"] != tc.want {
			t.Fatalf("codex turn/start effort = %v, want %q", params["effort"], tc.want)
		}
	}
}
