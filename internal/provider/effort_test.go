package provider

import (
	"slices"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

func TestCodexPlanUsesSelectedEffort(t *testing.T) {
	r := request()
	r.Plan, r.Effort = true, policy.EffortHigh
	w := script(planStart + planEnd)
	if _, err := w.run(t, "codex", r, agent.Hooks{}); err != nil {
		t.Fatal(err)
	}
	checkWire(t, w.sent[5:], `{"id":5,"method":"turn/start","params":{"threadId":"n","input":[{"type":"text","text":"offline probe"}],"summary":"auto","effort":"high","collaborationMode":{"mode":"plan","settings":{"model":"actual","reasoning_effort":"high","developer_instructions":null}}}}`)
}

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

	// Claude receives the model and the effort as separate options.
	for _, r := range []agent.Request{
		{Model: "opus", Effort: policy.EffortXHigh},
		{Model: "fable", Effort: policy.EffortMax},
		{Model: "fable", Effort: policy.EffortLow},
	} {
		args := claudeArgs(r)
		for option, want := range map[string]string{"--model": r.Model, "--effort": string(r.Effort)} {
			if i := slices.Index(args, option); i < 0 || i+1 >= len(args) || args[i+1] != want {
				t.Fatalf("claudeArgs missing %s %s: %v", option, want, args)
			}
		}
	}

	// Pi passes --thinking <level>.
	pArgs := piArgs(agent.Request{Model: "deepseek/deepseek-chat", Effort: policy.EffortLow})
	if i := slices.Index(pArgs, "--thinking"); i < 0 || pArgs[i+1] != "low" {
		t.Fatalf("piArgs missing --thinking low: %v", pArgs)
	}

	// Codex sends effort on turn/start without changing the selected tier.
	for _, tc := range []struct {
		effort policy.Effort
		want   string
	}{
		{policy.EffortHigh, "high"},
		{policy.EffortMax, "max"},
		{policy.EffortUltra, "ultra"},
		{policy.EffortPersistent, "persistent"},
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
