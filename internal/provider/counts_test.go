package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

func TestPiDoesNotResumeCountingAfterAMissingMessage(t *testing.T) {
	const init = `{"type":"response","id":"state","success":true}{"type":"response","id":"turn","success":true}`
	const end = `{"type":"agent_settled"}`
	item := func(n string) string {
		return fmt.Sprintf(`{"type":"message_end","message":{"role":"assistant","usage":{"input":%s,"output":0,"totalTokens":%s}}}`, n, n)
	}
	for _, tc := range []struct {
		seq  []string
		want int64
	}{
		{[]string{"2", "null", "2"}, -1}, {[]string{"2", "-1", "3"}, -1}, {[]string{"-1"}, -1},
		{[]string{"1", "9223372036854775807", "2"}, -1}, {[]string{"9223372036854775806", "1"}, math.MaxInt64},
		{[]string{"0"}, 0}, {[]string{"4", "0", "5"}, 9},
	} {
		in := init
		for _, n := range tc.seq {
			in += item(n)
		}
		v, err := script(in+end).run(t, "pi", request(), agent.Hooks{})
		if err != nil {
			t.Fatal(err)
		}
		u := v.Usage
		if tc.want < 0 {
			if u.Tokens != nil || u.Breakdown != nil {
				t.Fatal(tc, u)
			}
		} else if u.Tokens == nil || *u.Tokens != tc.want || u.Breakdown == nil || u.Breakdown.Input != tc.want {
			t.Fatal(tc, u)
		}
	}
}

func TestInvalidProviderTotalsAndCorrections(t *testing.T) {
	c := codexTurn{thread: "th", turn: "t", req: agent.Request{Ephemeral: true}, out: &answer{}}
	for _, n := range []string{"2", "-1", "0", "null"} {
		raw := fmt.Sprintf(`{"threadId":"th","turnId":"t","tokenUsage":{"total":{"inputTokens":%s,"outputTokens":0,"totalTokens":%s}}}`, n, n)
		if err := c.notice(packet{Method: "thread/tokenUsage/updated", Params: json.RawMessage(raw)}); err != nil {
			t.Fatal(err)
		}
		u := c.out.Usage
		ok := n == "2" || n == "0"
		if (u.Tokens != nil) != ok || (u.SessionTokens != nil) != ok || (u.Breakdown != nil) != ok {
			t.Fatal(n, u)
		}
		if ok && fmt.Sprint(*u.Tokens) != n {
			t.Fatal(n, u)
		}
		v, err := script(`{"id":1,"result":{"protocolVersion":1}}{"id":2,"result":{"sessionId":"a"}}{"id":3,"result":{"stopReason":"end_turn","usage":{"totalTokens":`+n+`}}}`).run(t, "agy", request(), agent.Hooks{})
		if err != nil || (v.Usage.Tokens != nil) != ok {
			t.Fatal(n, v, err)
		}
	}
	v, err := script(initQuota+`
 {"type":"assistant","message":{"model":"resolved"}}
 {"type":"assistant","message":{"content":[]}}
 {"type":"result","subtype":"success","usage":{"input_tokens":1,"output_tokens":-1}}
 `).run(t, "claude", request(), agent.Hooks{})
	if err != nil || v.Usage.Tokens != nil || v.Usage.Breakdown != nil || v.Usage.Model != "resolved" {
		t.Fatal(v, err)
	}
}

func TestProbeIgnoresUnrelatedLimitsAndResponses(t *testing.T) {
	userless := initQuota + `{"type":"other","response":{"request_id":"usage","subtype":"error"}}`
	raw := userless + gotUsage + `{"rate_limits":{"limits":[],"seven_day":null,"seven_day_cowork":{"utilization":18,"resets_at":"?"},
 "seven_day_extra":{"utilization":null},"five_hour":{"utilization":0},"seven_days":{"utilization":42},"seven_day_malformed":"??"}}}}`
	v, f := readProbe(t, "claude", raw)
	if len(v.Windows) != 2 || v.Windows[1].Name != "seven_day_cowork" || v.Windows[1].ResetsAt != nil || v.Windows[1].UsedPercent != 18 {
		t.Fatal(v)
	}
	i := slices.Index(f.launch.Args, "--setting-sources")
	if i < 0 || f.launch.Args[i+1] != "" || !slices.Contains(f.launch.Env, "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1") {
		t.Fatal(f.launch)
	}
	for _, req := range []string{`{"type":"control_request"}`, `{"type":"control_response","response":{"request_id":"init","subtype":"error"}}`} {
		if err := claudeQuota(script(req+initQuota+gotUsage+`{}}}`), &agent.Allowance{}); err == nil || errors.Is(err, io.EOF) {
			t.Fatal(req, err)
		}
	}
	if err := agyQuota(script(""), &agent.Allowance{}); !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	fw := &failSend{replay: script(`{"id":2,"result":{"rateLimits":{}}}`), fail: 0}
	if err := codexQuota(fw, &agent.Allowance{}); !errors.Is(err, injected) || fw.attempts != 1 {
		t.Fatal(err)
	}
}

func TestQuotaLabelsAndPartialLimits(t *testing.T) {
	var u agent.Usage
	addQuota(&u, "\tname", 0, nil)
	if len(u.Limits) != 0 {
		t.Fatal(u)
	}
	for _, tc := range []struct {
		n, want         int
		legacy, credits string
	}{
		{1, 1, "", `{}`}, {127, 128, "old", `{"availableCount":0}`}, {128, 128, "old", "null"},
	} {
		var rows []string
		for i := range tc.n {
			rows = append(rows, fmt.Sprintf(`"k%d":{"primary":{"usedPercent":2}}`, i))
		}
		raw := fmt.Sprintf(`{"id":2,"result":{"rateLimitsByLimitId":{%s},"rateLimits":{"limitId":"%s","primary":{"usedPercent":1}},"rateLimitResetCredits":%s}}`, strings.Join(rows, ","), tc.legacy, tc.credits)
		got, _ := readProbe(t, "codex", codexReady+raw)
		if len(got.Windows) != tc.want || (got.Resets != nil) != (tc.n == 127) {
			t.Fatal(tc, got)
		}
	}
}
