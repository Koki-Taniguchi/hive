package acpclient

import (
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/policy"
)

func TestDecideApproval(t *testing.T) {
	const ws = "/home/u/proj"
	modes := []policy.Permission{"", policy.Default, policy.AcceptEdits, policy.WorkspaceWrite, policy.Auto, policy.Bypass, "unknown"}
	edit := ApprovalRequest{Kind: ApprovalEdit, Path: ws + "/main.go"}
	for _, mode := range modes {
		for _, kind := range []ApprovalKind{ApprovalRead, ApprovalSearch} {
			if got := DecideApproval(mode, ws, ApprovalRequest{Kind: kind, Path: "/etc/passwd"}); got != DecideAllow {
				t.Errorf("%q %s: %s", mode, kind, got)
			}
		}
		want := DecideAsk
		switch mode {
		case policy.Auto, policy.Bypass:
			want = DecideAllow
		}
		for _, req := range []ApprovalRequest{
			{Kind: ApprovalCommand, Command: "rm -rf /"},
			{Kind: ApprovalNetwork},
			{Kind: ApprovalEdit, Path: "/etc/passwd"},
			{Kind: "unknown"},
		} {
			if got := DecideApproval(mode, ws, req); got != want {
				t.Errorf("%q %+v: %s, want %s", mode, req, got, want)
			}
		}
		if mode == policy.AcceptEdits {
			want = DecideAllow
		}
		if got := DecideApproval(mode, ws, edit); got != want {
			t.Errorf("%q edit inside: %s, want %s", mode, got, want)
		}
	}
}

func TestAcceptEditsPaths(t *testing.T) {
	cases := []struct {
		ws, path string
		want     ApprovalDecision
	}{
		{"/home/u/proj", "/home/u/proj/a/b.go", DecideAllow},
		{"/home/u/proj/", "/home/u/proj/a.go", DecideAllow},
		{"/home/u/proj", "/home/u/proj", DecideAllow},
		{"/home/u/proj", "/home/u/proj/./a//b.go", DecideAllow},
		{"/home/u/proj/../proj", "/home/u/proj/a.go", DecideAllow},
		{"/home/u/proj", "/home/u/proj/a/../b.go", DecideAllow},
		{"/", "/etc/hosts", DecideAllow},
		{"/home/u/proj", "/home/u/proj/../outside", DecideAsk},
		{"/home/u/proj", "/home/u/proj/a/../../outside", DecideAsk},
		{"/home/u/proj", "/home/u/project/a.go", DecideAsk},
		{"/home/u/proj", "/home/u", DecideAsk},
		{"/home/u/proj", "a.go", DecideAsk},
		{"/home/u/proj", "../proj/a.go", DecideAsk},
		{"/home/u/proj", "", DecideAsk},
		{"", "/home/u/proj/a.go", DecideAsk},
		{"proj", "proj/a.go", DecideAsk},
	}
	for _, tc := range cases {
		req := ApprovalRequest{Kind: ApprovalEdit, Path: tc.path}
		if got := DecideApproval(policy.AcceptEdits, tc.ws, req); got != tc.want {
			t.Errorf("workspace %q path %q: %s, want %s", tc.ws, tc.path, got, tc.want)
		}
	}
}
