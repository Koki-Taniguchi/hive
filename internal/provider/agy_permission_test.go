package provider

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/meter"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

func TestACPOptionIdentity(t *testing.T) {
	allow := acpOption{"Y", "allow_once"}
	reject := acpOption{"N", "reject_once"}
	always := acpOption{"permanent", "allow_always"}
	for _, tc := range []struct {
		name    string
		options []acpOption
		want    permissionOptions
	}{
		{"once", []acpOption{allow, reject, always}, permissionOptions{"Y", "N"}},
		{"grant_only", []acpOption{allow}, permissionOptions{"Y", ""}},
		{"deny_only", []acpOption{reject}, permissionOptions{"", "N"}},
		{"always_only", []acpOption{always}, permissionOptions{}},
		{"blank", []acpOption{allow, {" ", "reject_once"}}, permissionOptions{}},
		{"ambiguous_approval", []acpOption{allow, {"other", "allow_once"}, reject}, permissionOptions{}},
		{"ambiguous_refusal", []acpOption{allow, reject, {"other", "reject_once"}}, permissionOptions{}},
		{"opposite", []acpOption{allow, {"Y", "reject_once"}}, permissionOptions{}},
		{"permanent_alias", []acpOption{allow, reject, {"N", "allow_always"}}, permissionOptions{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for range 2 {
				if got := oneShotOptions(tc.options); got != tc.want {
					t.Fatalf("%v: got %+v want %+v", tc.options, got, tc.want)
				}
				slices.Reverse(tc.options)
			}
		})
	}
}

const acpPermissionRequest = `{"sessionId":"s","toolCall":{"title":"edit","rawInput":{"path":"x"}},"options":[{"kind":"allow_once","optionId":"Y"},{"kind":"reject_once","optionId":"N"}]}`

func TestACPOnlyCurrentTurnCanAsk(t *testing.T) {
	for _, tc := range []struct {
		name, session, body string
		prompting           bool
	}{
		{"during_setup", "s", acpPermissionRequest, false},
		{"other_session", "other", acpPermissionRequest, true},
		{"no_session", "", "{}", true},
		{"blank_session", " ", strings.Replace(acpPermissionRequest, `"s"`, `" "`, 1), true},
		{"invalid_encoding", "s", strings.Replace(acpPermissionRequest, "edit", "edit\xff", 1), true},
		{"malformed_title", "s", strings.Replace(acpPermissionRequest, `"edit"`, "7", 1), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := agyPermission(json.RawMessage(tc.body), tc.prompting, tc.session, "run", neverApprove(t)); got != "" {
				t.Fatalf("selected %q", got)
			}
		})
	}
}

func TestACPRequiresAnExplicitOneShotGrant(t *testing.T) {
	for _, tc := range []struct {
		name     string
		decision agent.Decision
		want     string
	}{
		{"yes", agent.Decision{Allow: true}, "Y"}, {"no", agent.Decision{}, "N"},
		{"conflict", agent.Decision{Allow: true, Message: "no"}, "N"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			asked := 0
			h := agent.Hooks{Confirm: func(a agent.Approval) agent.Decision {
				asked++
				if a != (agent.Approval{Run: "run", Action: "agy edit", Details: `{"path":"x"}`}) {
					t.Fatal(a)
				}
				return tc.decision
			}}
			if got := agyPermission(json.RawMessage(acpPermissionRequest), true, "s", "run", h); got != tc.want || asked != 1 {
				t.Fatal(got, asked)
			}
		})
	}
}

func TestACPNoGrantOptionNeverPrompts(t *testing.T) {
	body := strings.Replace(acpPermissionRequest, "allow_once", "allow_always", 1)
	if got := agyPermission(json.RawMessage(body), true, "s", "run", neverApprove(t)); got != "N" {
		t.Fatal(got)
	}
	if got, allowed := agyPermissionWithMode(json.RawMessage(acpPermissionRequest), true, "s", agent.Request{Key: "run", Permission: policy.Auto}, neverApprove(t)); got != "Y" || !allowed {
		t.Fatalf("Auto mode should auto-allow valid ACP tool call without prompting, got %q", got)
	}
}

func TestACPRejectsValidGrantBeforePrompt(t *testing.T) {
	f := script(`{"id":1,"result":{"protocolVersion":1}}{"id":2,"result":{"sessionId":"s"}}
 {"id":"before","method":"session/request_permission","params":` + acpPermissionRequest + `}
 {"id":3,"result":{}}
 {"id":4,"result":{"stopReason":"end_turn"}}`)
	r := request()
	r.Model = "m"
	if _, err := f.run(t, "agy", r, neverApprove(t)); err != nil {
		t.Fatal(err)
	}
	checkWire(t, f.sent[3:4], `{"jsonrpc":"2.0","id":"before","result":{"outcome":{"outcome":"cancelled"}}}`)
}

// Recorded from Antigravity 1.6.4: it ends the turn right after a refusal.
func TestAgyGoesOnAfterARefusal(t *testing.T) {
	const start = `{"id":1,"result":{"protocolVersion":1}}{"id":2,"result":{"sessionId":"s"}}`
	const refused = `{"id":"ask","method":"session/request_permission","params":` + acpPermissionRequest + `}`
	say := func(text string) string {
		return `{"method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"` + text + `"}}}}`
	}
	end := func(id int, usage string) string {
		return fmt.Sprintf(`{"id":%d,"result":{"stopReason":"end_turn"%s}}`, id, usage)
	}
	const small = `,"usage":{"inputTokens":3,"outputTokens":2,"totalTokens":5}`
	const large = `,"usage":{"inputTokens":4,"outputTokens":1,"cachedReadTokens":20,"totalTokens":25}`
	total := func(n int64) *int64 { return &n }
	for _, tc := range []struct {
		name, wire, text string
		prompts          int
		tokens           *int64
		parts            *meter.Tokens
	}{
		{"goes_on", say("First. ") + refused + end(3, small) + say("Done.") + end(4, large), "First. Done.", 2, total(30), &meter.Tokens{Input: 7, Output: 3, Read: 20}},
		{"already_answered", refused + say("Done.") + end(3, small), "Done.", 1, total(5), &meter.Tokens{Input: 3, Output: 2}},
		{"blank_is_no_answer", refused + say(" ") + end(3, small) + say("Done.") + end(4, small), " Done.", 2, total(10), &meter.Tokens{Input: 6, Output: 4}},
		{"unknown_first", refused + end(3, "") + say("Done.") + end(4, small), "Done.", 2, nil, nil},
		{"unknown_second", refused + end(3, small) + say("Done.") + end(4, ""), "Done.", 2, nil, nil},
		{"overflow", refused + end(3, `,"usage":{"totalTokens":9223372036854775807}`) + say("Done.") + end(4, small), "Done.", 2, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := script(start + tc.wire)
			out, err := f.run(t, "agy", request(), agent.Hooks{})
			if err != nil || out.Text != tc.text || strings.TrimSpace(out.FinalText()) != "Done." || !reflect.DeepEqual(out.Usage.Tokens, tc.tokens) || !reflect.DeepEqual(out.Usage.Breakdown, tc.parts) {
				t.Fatalf("%+v %v", out, err)
			}
			var prompts []string
			for _, m := range f.sent {
				if m["method"] == "session/prompt" {
					prompts = append(prompts, m["params"].(object)["prompt"].([]any)[0].(object)["text"].(string))
				}
			}
			if len(prompts) != tc.prompts || prompts[0] != request().Prompt || tc.prompts > 1 && prompts[1] != agyGoOn {
				t.Fatal(prompts)
			}
		})
	}

	// It stops asking at some point, and a failure is still reported.
	wire := start
	for n := range maxAgyDeclines + 1 {
		wire += refused + end(3+n, small)
	}
	f := script(wire)
	if out, err := f.run(t, "agy", request(), agent.Hooks{}); err != nil || out.Text != "" || *out.Usage.Tokens != 5*(maxAgyDeclines+1) {
		t.Fatal(out, err)
	}
	f = script(start + refused + end(3, small) + `{"id":4,"result":{"stopReason":"cancelled"}}`)
	if _, err := f.run(t, "agy", request(), agent.Hooks{}); err == nil || !strings.Contains(err.Error(), "before end_turn") {
		t.Fatal(err)
	}
	f = script(start + refused + end(3, small) + say("Do"))
	if out, err := f.run(t, "agy", request(), agent.Hooks{}); err == nil || out.Text != "Do" || out.Usage.Tokens != nil || out.Usage.Breakdown != nil {
		t.Fatal(out, err)
	}
	// The limit can run out between the prompts.
	const tool = `{"method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"tool_call","toolCallId":"t","title":"read","status":"completed"}}}`
	const context = `{"method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"usage_update","used":120,"size":1000}}}`
	before := start + context + tool + say("First.") + refused + end(3, small)
	if out := checkStop(t, "agy", before+say("⚠ Quota pool exhausted.")+end(4, `,"usage":{"totalTokens":0}`), agent.UsageLimit); out.Text != "First." {
		t.Fatal(out)
	}
	checkStop(t, "agy", before+say("⚠ Quota pool exhausted.")+end(4, small), "")
	checkStop(t, "agy", before+say("The log showed: Quota pool exhausted.")+end(4, ""), "")
}
