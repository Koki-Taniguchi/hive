package provider

import (
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

const (
	claudeQuiet      = "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1"
	claudeNoThinking = "MAX_THINKING_TOKENS=0"
)

func TestClaudeQuickRun(t *testing.T) {
	for _, tc := range []struct {
		name            string
		readOnly, quick bool
		effort          policy.Effort
		want            string
		thinking        bool
	}{
		{"turn", false, false, policy.EffortLow, "low", true},
		{"read-only", true, false, policy.EffortLow, "low", true},
		{"quick", true, true, "", "low", false},
		{"quick and low", true, true, policy.EffortLow, "low", false},
		{"quick with more effort", true, true, policy.EffortMedium, "medium", true},
	} {
		f, r := script(""), request()
		r.ReadOnly, r.Quick, r.Effort = tc.readOnly, tc.quick, tc.effort
		f.run(t, "claude", r, agent.Hooks{}) // ends without a result
		if f.calls != 1 {
			t.Fatal(tc.name, f.calls)
		}
		i := slices.Index(f.launch.Args, "--effort")
		if i < 0 || f.launch.Args[i+1] != tc.want {
			t.Error(tc.name, f.launch.Args)
		}
		if slices.Contains(f.launch.Env, claudeQuiet) != tc.readOnly || slices.Contains(f.launch.Env, claudeNoThinking) == tc.thinking {
			t.Error(tc.name, f.launch.Env)
		}
	}
}

func TestQuickRunOfOtherCLIs(t *testing.T) {
	r := request()
	r.Quick = true
	w := script(`{"id":1,"result":{"userAgent":"test"}}
		{"id":2,"result":{"thread":{"id":"t","ephemeral":true},"sandbox":{"type":"readOnly","networkAccess":false},"approvalPolicy":"on-request","approvalsReviewer":"user"}}
		{"id":3,"result":{"turn":{"id":"ok"}}}
		{"method":"turn/completed","params":{"threadId":"t","turn":{"id":"ok","status":"completed"}}}`)
	if _, err := w.run(t, "codex", r, agent.Hooks{}); err != nil {
		t.Fatal(err)
	}
	if got := w.sent[len(w.sent)-1]["params"].(object)["effort"]; got != "low" {
		t.Error("codex", got)
	}
	if slices.Contains(w.launch.Env, claudeQuiet) || slices.Contains(w.launch.Env, claudeNoThinking) {
		t.Error("codex", w.launch.Env)
	}
	if args := strings.Join(piArgs(r), " "); !strings.HasSuffix(args, "--thinking off") || strings.Count(args, "--thinking") != 1 {
		t.Error("pi", args)
	}
}

func TestAgyQuickRunNeedsNoLowLevel(t *testing.T) {
	r := request()
	r.Model, r.Quick = "gemini-4-neon", true // offers high and xhigh
	w := script(agyConfigStart + `{"id":3,"result":{"stopReason":"end_turn"}}`)
	if out, err := w.run(t, "agy", r, agent.Hooks{}); err != nil || out.Usage.Model != "gemini-4-neon" || len(w.sent) != 3 || w.sent[2]["method"] != "session/prompt" {
		t.Fatal(out, err, w.sent)
	}
	// Any other failure still stops the run.
	w = script(strings.Replace(agyConfigStart, `{"value":"high"}`, `{"value":"low"}`, 1) + `{"id":3,"result":{"configOptions":[
		{"id":"model","currentValue":"gemini-4-carbon"},{"id":"thought_level","currentValue":"low"}]}}`)
	if _, err := w.run(t, "agy", r, agent.Hooks{}); err == nil || !strings.Contains(err.Error(), "changed the selected model") || len(w.sent) != 3 {
		t.Fatal(err, w.sent)
	}
	r.Model = "gemini-4-carbon"
	const refused = `,"error":{"code":-1,"message":"secret"}}`
	w = script(agyConfigStart + `{"id":3` + refused + `{"id":4` + refused)
	if _, err := w.run(t, "agy", r, agent.Hooks{}); err == nil || w.sent[len(w.sent)-1]["method"] != "session/set_config_option" {
		t.Fatal("a rejected model still ran", err, w.sent)
	}
}
