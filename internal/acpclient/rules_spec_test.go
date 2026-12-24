package acpclient

import (
	_ "embed"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/policy"
)

//go:embed testdata/approval.txt
var approvalCases string

func TestApprovalsMatchLean(t *testing.T) {
	rows := strings.Split(strings.TrimSpace(approvalCases), "\n")
	if len(rows) != 50 {
		t.Fatal(rows)
	}
	for _, row := range rows {
		f := strings.Fields(row)
		req := ApprovalRequest{Kind: ApprovalKind(f[1]), Path: "/work/../etc/hosts"}
		if f[2] == "1" {
			req.Path = "/work/a.go"
		}
		want := DecideAsk
		if f[3] == "1" {
			want = DecideAllow
		}
		if got := DecideApproval(policy.Permission(f[0]), "/work", req); got != want {
			t.Error(row, got)
		}
	}
}
