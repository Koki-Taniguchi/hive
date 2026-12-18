package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestPermissionModeFollowsHiveThreadOnly(t *testing.T) {
	w := setup(t)
	isolate(t, w)
	t.Chdir(w.dir)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(exe, filepath.Join(w.bin, "claude")); err != nil {
		t.Fatal(err)
	}
	expect := func(want policy.Permission, args ...string) {
		t.Helper()
		body := invoke(t, 0, args...)
		var result usecase.Outcome
		if json.Unmarshal([]byte(body), &result) != nil || result.Turn.At.Permission != want || result.Turn.Reply.Session != "" {
			t.Fatal(args, body)
		}
	}
	expect(policy.WorkspaceWrite, "thread", "start", "--permission-mode", "workspace-write", "--request-id", "project", "--json", "first")
	expect(policy.WorkspaceWrite, "-c", "-p", "--json", "follow-up")
	if got := invoke(t, 0, "thread", "status", "project"); !strings.Contains(got, "workspace-write") {
		t.Fatal(got)
	}
	expect("", "--resume", "project", "--provider", "claude", "-p", "--json", "review")
	expect(policy.AcceptEdits, "-c", "--permission-mode", "acceptEdits", "-p", "--json", "fix")
	expect("", "-c", "--permission-mode", "default", "-p", "--json", "read")
	expect(policy.Auto, "-c", "--provider", "codex", "--permission-mode", "auto", "-p", "--json", "audit")
	expect(policy.Bypass, "-c", "--permission-mode", "bypassPermissions", "-p", "--json", "test-only")
	expect("", "-c", "-p", "--json", "check")
}
