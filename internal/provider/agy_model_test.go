package provider

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

const agyConfigHello = `{"id":1,"result":{"protocolVersion":1,"agentCapabilities":{"sessionCapabilities":{"resume":{}}}}}`
const agyConfigStart = agyConfigHello + `{"id":2,"result":{"sessionId":"s","configOptions":[
    {"id":"unrelated","currentValue":true},
    {"id":"model","currentValue":"gemini-4-neon","options":[{"value":"gemini-4-neon"},{"value":"gemini-4-carbon"}]},
    {"id":"thought_level","currentValue":"high","options":[{"value":"high"},{"value":"xhigh"}]}]}}`
const agyCarbonSelected = `{"id":3,"result":{"configOptions":[
    {"id":"model","currentValue":"gemini-4-carbon"},
    {"id":"thought_level","currentValue":"high","options":[{"value":"low"},{"value":"medium"},{"value":"high"}]}]}}`

func TestAgySelectsModelAndEffortIndependently(t *testing.T) {
	for _, tc := range []struct {
		model  string
		effort policy.Effort
		resume string
	}{
		{"gemini-4-carbon", policy.EffortLow, ""},
		{"gemini-4-carbon-low", "", "s"},
		{"gemini-4-carbon-high", policy.EffortLow, ""},
	} {
		r := request()
		r.Model, r.Effort, r.ResumeID = tc.model, tc.effort, tc.resume
		w := script(agyConfigStart + agyCarbonSelected + `
        {"method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"config_option_update"}}}
        {"id":4,"result":{"configOptions":[{"id":"model","currentValue":"gemini-4-carbon"},{"id":"thought_level","currentValue":"low"}]}}
        {"id":5,"result":{"stopReason":"end_turn"}}`)
		res, err := w.run(t, "agy", r, agent.Hooks{})
		if err != nil || res.Usage.Model != "gemini-4-carbon" {
			t.Fatal(tc, res.Usage.Model, err)
		}
		checkWire(t, w.sent[2:], `
        {"id":3,"jsonrpc":"2.0","method":"session/set_config_option","params":{"sessionId":"s","configId":"model","value":"gemini-4-carbon"}}
        {"id":4,"jsonrpc":"2.0","method":"session/set_config_option","params":{"sessionId":"s","configId":"thought_level","value":"low"}}
        {"id":5,"jsonrpc":"2.0","method":"session/prompt","params":{"sessionId":"s","prompt":[{"type":"text","text":"offline probe"}]}}`)
	}
	for _, tc := range []struct {
		model    string
		effort   policy.Effort
		response string
		id       int
	}{
		{"gemini-4-neon", policy.EffortHigh, "", 3},
		{"gemini-4-carbon", "", agyCarbonSelected, 4},
		{"", policy.EffortXHigh, `{"id":3,"result":{"configOptions":[{"id":"thought_level","currentValue":"xhigh"}]}}`, 4},
	} {
		r := request()
		r.Model, r.Effort = tc.model, tc.effort
		w := script(agyConfigStart + tc.response + fmt.Sprintf(`{"id":%d,"result":{"stopReason":"end_turn"}}`, tc.id))
		if _, err := w.run(t, "agy", r, agent.Hooks{}); err != nil || len(w.sent) != tc.id || w.sent[tc.id-1]["method"] != "session/prompt" {
			t.Fatal(tc, err, w.sent)
		}
	}
}

func TestAgyStopsBeforePromptOnRejectedSelection(t *testing.T) {
	for _, tc := range []struct{ reply, reason string }{
		{agyCarbonSelected, "does not support effort"},
		{`{"id":3,"error":{"code":-1,"message":"secret"}}`, "rejected"},
		{`{"id":3,"result":{"configOptions":[{"id":"model","currentValue":"other"}]}}`, "did not apply"},
		{`{"id":3,"result":{}}`, "did not apply"},
	} {
		r := request()
		r.Model, r.Effort = "gemini-4-carbon", policy.EffortXHigh
		w := script(agyConfigStart + tc.reply)
		_, err := w.run(t, "agy", r, agent.Hooks{})
		if err == nil || !strings.Contains(err.Error(), tc.reason) || strings.Contains(err.Error(), "secret") || len(w.sent) != 3 || w.sent[2]["method"] != "session/set_config_option" {
			t.Fatal(tc, err, w.sent)
		}
	}
	r := request()
	r.Model, r.Effort = "gemini-4-carbon", policy.EffortLow
	w := script(agyConfigStart + agyCarbonSelected + `{"id":4,"result":{"configOptions":[
		{"id":"model","currentValue":"gemini-4-neon"},{"id":"thought_level","currentValue":"low"}]}}`)
	if _, err := w.run(t, "agy", r, agent.Hooks{}); err == nil || !strings.Contains(err.Error(), "changed the selected model") || len(w.sent) != 4 {
		t.Fatal(err, w.sent)
	}
}

func TestAgyLegacySelectionUsesAvailableIDs(t *testing.T) {
	const variants = `"models":{"currentModelId":"gemini-4-carbon-high","availableModels":[{"modelId":"gemini-4-carbon-medium"},{"modelId":"gemini-4-carbon-high"},{"modelId":"vendor-only"}]}`
	for _, tc := range []struct {
		metadata, model string
		effort          policy.Effort
		want            string
	}{
		{variants, "gemini-4-carbon", policy.EffortHigh, "gemini-4-carbon-high"},
		{variants, "gemini-4-carbon-high", policy.EffortMedium, "gemini-4-carbon-medium"},
		{variants, "gemini-4-carbon", "", "gemini-4-carbon-high"},
		{strings.Replace(variants, "gemini-4-carbon-high", "another", 1), "gemini-4-carbon", "", "gemini-4-carbon-medium"},
		{variants, "", policy.EffortMedium, "gemini-4-carbon-medium"},
		{variants, "gemini-4-carbon", policy.EffortXHigh, ""},
		{variants + `,"configOptions":[{"id":"model","options":[{"value":"another"}]}]`, "vendor-only", "", "vendor-only"},
		{`"models":{}`, "gemini-4-neon", policy.EffortXHigh, "gemini-4-neon-xhigh"},
		{`"models":{}`, "gemini-4-neon-high", policy.EffortLow, "gemini-4-neon-low"},
		{`"models":{}`, "gemini-pro-orchestrator-neon", "", "gemini-pro-orchestrator-neon"},
		{`"models":{}`, "gemini-pro-orchestrator-neon", policy.EffortHigh, ""},
		{`"models":{}`, "", policy.EffortHigh, ""},
	} {
		r := request()
		r.Model, r.Effort = tc.model, tc.effort
		w := script(agyConfigHello + `{"id":2,"result":{"sessionId":"s",` + tc.metadata + `}}{"id":3,"result":{}}{"id":4,"result":{"stopReason":"end_turn"}}`)
		_, err := w.run(t, "agy", r, agent.Hooks{})
		if tc.want == "" {
			if err == nil || len(w.sent) != 2 {
				t.Fatal(tc, err, w.sent)
			}
		} else if err != nil || len(w.sent) != 4 || w.sent[2]["method"] != "session/set_model" || w.sent[2]["params"].(object)["modelId"] != tc.want {
			t.Fatal(tc, err, w.sent)
		}
	}
}
