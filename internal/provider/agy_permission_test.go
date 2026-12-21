package provider

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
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
	if got := agyPermissionWithMode(json.RawMessage(acpPermissionRequest), true, "s", "run", policy.Auto, neverApprove(t)); got != "Y" {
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
