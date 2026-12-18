package provider

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

const initQuota = `{"type":"control_response","response":{"subtype":"success","request_id":"init"}}`
const gotUsage = `{"type":"control_response","response":{"subtype":"success","request_id":"usage","response":`
const codexReady = `{"id":1,"result":{}}`
const agyDoc = `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"buckets":[{"id":"a","remaining_fraction":0.25,"reset_time":"1970-01-01T00:00:02Z"},{"id":"c","remaining_fraction":1.1},{"id":"d","remaining_fraction":-0.01},{"id":"missing"}]},{"buckets":[{"id":"b","remaining_fraction":0},{"id":"z","remaining_fraction":1}]}]}}}`

func readProbe(t *testing.T, name, raw string) (agent.Allowance, *replay) {
	t.Helper()
	f := script(raw)
	conn, err := New(f, []string{"HOME=/mine", "SECRET=hidden"}).Resolve(name, "")
	if err != nil || conn.ReadLimits == nil {
		t.Fatal(err)
	}
	v, err := conn.ReadLimits(t.Context())
	if err != nil || f.calls != 1 || f.launch.Dir != "/mine" || f.launch.Binary != name || slices.Contains(f.launch.Env, "SECRET=hidden") {
		t.Fatal(err, f.launch)
	}
	return v, f
}

func TestCodexOnlyReadsLimits(t *testing.T) {
	v, f := readProbe(t, "codex", codexReady+`{"id":2,"result":{
 "ordinaryUsageAllowed":false,"rateLimitResetCredits":{"availableCount":2},
 "rateLimits":{"limitId":"codex","primary":{"usedPercent":1},"secondary":{"usedPercent":99}},
 "rateLimitsByLimitId":{"codex":{"primary":{"usedPercent":82}},"x":{"limitId":"special","secondary":{"usedPercent":7,"windowDurationMins":10080,"resetsAt":2}}}}}`)
	if v.Allowed == nil || *v.Allowed || v.Resets == nil || *v.Resets != 2 || len(v.Windows) != 3 || v.Windows[0].Name != "codex/primary" || v.Windows[0].UsedPercent != 82 || v.Windows[1].Name != "special/weekly" || v.Windows[1].ResetsAt == nil || v.Windows[1].ResetsAt.Unix() != 2 || v.Windows[2].UsedPercent != 99 {
		t.Fatal(v)
	}
	checkWire(t, f.sent, `
 {"id":1,"method":"initialize","params":{"clientInfo":{"name":"hive","version":"0.1.0"},"capabilities":{"experimentalApi":false}}}
 {"method":"initialized","params":{}}
 {"id":2,"method":"account/rateLimits/read","params":{"excludeResetCreditDetails":true}}`)
	if !slices.Equal(f.launch.Args, temporaryCodexArgs()) || f.launch.SingleDocument {
		t.Fatal(f.launch)
	}
	v, _ = readProbe(t, "codex", codexReady+`{"id":2,"result":{"rateLimits":{"primary":{"usedPercent":0,"windowDurationMins":300}},"rateLimitResetCredits":{"availableCount":-1}}}`)
	if v.Allowed != nil || v.Resets != nil || len(v.Windows) != 1 || v.Windows[0].Name != "5h" || v.Windows[0].UsedPercent != 0 {
		t.Fatal(v)
	}
}

func TestClaudeControlWithoutPrompt(t *testing.T) {
	v, f := readProbe(t, "claude", initQuota+`{"type":"system"}{"type":"control_response","response":{"request_id":"unknown"}}`+gotUsage+`{"rate_limits_available":true,"rate_limits":{"five_hour":{"utilization":36,"resets_at":"1970-01-01T00:00:02Z"},"seven_day":{"utilization":0},"seven_day_opus":{"utilization":4},"invalid":{"utilization":3},"unknown":null}}}}`)
	if len(v.Windows) != 3 || v.Windows[0].UsedPercent != 36 || v.Windows[0].ResetsAt.Unix() != 2 || v.Windows[1].UsedPercent != 0 || v.Windows[2].Name != "seven_day_opus" {
		t.Fatal(v)
	}
	if !slices.Contains(f.launch.Env, "CLAUDE_CODE_SKIP_PROMPT_HISTORY=1") || !slices.Contains(f.launch.Env, "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1") || f.launch.SingleDocument {
		t.Fatal(f.launch)
	}
	for _, flag := range []string{"--strict-mcp-config", "--no-session-persistence", "--setting-sources", "--settings", `{"disableAllHooks":true}`} {
		if !slices.Contains(f.launch.Args, flag) {
			t.Fatal(f.launch)
		}
	}
	checkWire(t, f.sent, `
 {"type":"control_request","request_id":"init","request":{"subtype":"initialize","hooks":null}}
 {"type":"control_request","request_id":"usage","request":{"subtype":"get_usage"}}`)
	for _, data := range []string{`{"rate_limits_available":true,"rate_limits":null}`, `{"rate_limits_available":false,"rate_limits":{"five_hour":{"utilization":5}}}`} {
		v, _ = readProbe(t, "claude", initQuota+gotUsage+data+`}}`)
		if len(v.Windows) != 0 {
			t.Fatal(v)
		}
	}
	v, _ = readProbe(t, "claude", initQuota+`{"type":"rate_limit_event","rate_limit_info":{"rateLimitType":"five_hour","utilization":0.33}}`+gotUsage+`{"rate_limits":null}}}`)
	if len(v.Windows) != 1 || v.Windows[0].UsedPercent != 33 {
		t.Fatal(v)
	}
}

func TestAgyUsesUsageCommandAndPiSkipsProbe(t *testing.T) {
	v, f := readProbe(t, "agy", agyDoc)
	if !f.launch.SingleDocument || f.launch.TemporaryAgy || !slices.Equal(f.launch.Args, []string{"usage", "--json"}) || len(f.sent) != 0 {
		t.Fatal(f.launch, f.sent)
	}
	if len(v.Windows) != 3 || v.Windows[0].Name != "a" || v.Windows[0].UsedPercent != 75 || v.Windows[0].ResetsAt.Unix() != 2 || v.Windows[1].UsedPercent != 100 || v.Windows[2].UsedPercent != 0 {
		t.Fatal(v)
	}
	reg := New(f, []string{"HOME=/h"})
	conn, err := reg.Resolve("pi", "")
	if err != nil || conn.ReadLimits != nil {
		t.Fatal(err)
	}
	if _, err := reg.adapters["pi"].readLimits(t.Context()); err == nil || f.calls != 1 {
		t.Fatal(err)
	}
}

func TestProbeErrorsDoNotStartTurns(t *testing.T) {
	for _, tc := range []struct{ name, data string }{
		{"codex", ""}, {"codex", codexReady + `{"id":2,"error":{"code":-32600,"message":"hidden"}}`},
		{"claude", ""}, {"claude", initQuota + `{"type":"control_request"}`}, {"claude", initQuota + gotUsage + `null}}`}, {"claude", `{"type":"control_response","response":{"request_id":"init","subtype":"error"}}`},
		{"agy", ""}, {"agy", `{"status":"FAILED","command":{"name":"usage"}}`}, {"agy", `{"status":"SUCCESS","command":{"name":"another"}}`},
	} {
		f := script(tc.data)
		for _, home := range []string{"/home", "relative"} {
			c, _ := New(f, []string{"HOME=" + home}).Resolve(tc.name, "")
			if v, err := c.ReadLimits(t.Context()); err == nil || strings.Contains(err.Error(), "hidden") || len(v.Windows) > 0 || f.calls != 1 {
				t.Fatal(tc, v, err, f.calls)
			}
		}
	}
	for i := range 2 {
		w := &failSend{replay: script(initQuota), fail: i}
		if err := claudeQuota(w, &agent.Allowance{}); !errors.Is(err, injected) {
			t.Fatal(err)
		}
	}
}
func TestQuotaWindowLimits(t *testing.T) {
	var u agent.Usage
	for _, k := range []string{"", strings.Repeat("a", 257), "bad\nvalue"} {
		addQuota(&u, k, 1, nil)
	}
	for _, n := range []float64{-1, math.NaN(), math.Inf(1)} {
		addQuota(&u, "bad", n, nil)
	}
	if len(u.Limits) != 0 {
		t.Fatal(u)
	}
	addQuota(&u, strings.Repeat("a", 256), math.MaxFloat64, nil)
	if len(u.Limits) != 1 || u.Limits[0].UsedPercent != math.MaxFloat64 {
		t.Fatal(u)
	}
	for i := range 128 {
		addQuota(&u, fmt.Sprint(i), 10, nil)
	}
	addQuota(&u, "0", 42, nil)
	if len(u.Limits) != 128 || u.Limits[1].Name != "0" || u.Limits[1].UsedPercent != 42 {
		t.Fatal(u)
	}
}
