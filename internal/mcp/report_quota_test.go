package mcp

import (
	"fmt"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"strings"
	"testing"
)

func TestReportQuotaOnlyForAutomaticDelegation(t *testing.T) {
	id := "child-" + strings.Repeat("a", 32)
	for _, access := range []policy.Tools{{}, {AutoDelegate: true}, {Targets: "agy"}, {AutoDelegate: true, Targets: "agy"}} {
		for _, tc := range []struct {
			thread, kind, extra string
			valid               bool
		}{
			{id, "usage_limit", "", true}, {id, "rate_limit", "", true}, {id, "spend_limit", "", false},
			{"other", "rate_limit", "", false}, {id, "rate_limit", `,"target":"codex"`, false},
			{id, "usage_limit", `,"until":888`, false},
		} {
			raw := fmt.Sprintf(`{"name":"report_quota","arguments":{"thread":%q,"kind":%q%s}}`, tc.thread, tc.kind, tc.extra)
			_, _, ok := parseCall([]byte(raw), available(access))
			if ok != (tc.valid && access.AutoDelegate && access.Targets != "") {
				t.Fatal(access, raw, ok)
			}
		}
	}
}
