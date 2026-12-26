package main

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/infra/automation"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

type stubHost struct {
	calls []host.Request
	reply string
}

func (s *stubHost) Call(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
	s.calls = append(s.calls, q)
	if q.Op == host.Send {
		return host.Response{
			Outcome: &usecase.Outcome{
				Turn: domain.Turn{
					At:    policy.Anchor{Thread: q.Submit.ThreadID()},
					Reply: agent.Result{Text: s.reply},
				},
			},
		}, nil
	}
	return host.Response{}, nil
}

func TestManageSchedulesCLI(t *testing.T) {
	home := t.TempDir()
	proj := t.TempDir()
	ctx := context.Background()
	stub := &stubHost{reply: "All green"}

	var out bytes.Buffer
	if err := manageSchedules(ctx, home, []string{"list"}, stub, &out); err != nil {
		t.Fatalf("list empty: %v", err)
	}
	if !strings.Contains(out.String(), "No scheduled tasks") {
		t.Fatalf("expected empty list message, got %q", out.String())
	}

	out.Reset()
	if err := manageSchedules(ctx, home, []string{
		"add",
		"--name", "Daily check",
		"--prompt", "Check open PRs",
		"--cron", "0 9 * * *",
		"--project", proj,
		"--target", "reuse_thread",
		"--delivery", "steer_or_start",
	}, stub, &out); err != nil {
		t.Fatalf("add failed: %v", err)
	}
	line := out.String()
	fields := strings.Fields(line)
	if len(fields) < 3 || fields[0] != "Created" {
		t.Fatalf("unexpected add output: %q", line)
	}
	id := fields[2]

	out.Reset()
	if err := manageSchedules(ctx, home, []string{"show", id}, stub, &out); err != nil {
		t.Fatalf("show failed: %v", err)
	}
	if !strings.Contains(out.String(), "Daily check") || !strings.Contains(out.String(), "reuse_thread") {
		t.Fatalf("unexpected show output: %q", out.String())
	}

	out.Reset()
	if err := manageSchedules(ctx, home, []string{"edit", id, "--name", "Morning check", "--interval", "5m"}, stub, &out); err != nil {
		t.Fatalf("edit failed: %v", err)
	}

	out.Reset()
	if err := manageSchedules(ctx, home, []string{"pause", id}, stub, &out); err != nil {
		t.Fatalf("pause failed: %v", err)
	}

	out.Reset()
	if err := manageSchedules(ctx, home, []string{"resume", id}, stub, &out); err != nil {
		t.Fatalf("resume failed: %v", err)
	}

	out.Reset()
	if err := manageSchedules(ctx, home, []string{"run", id}, stub, &out); err != nil {
		t.Fatalf("run failed: %v", err)
	}
	if !strings.Contains(out.String(), "All green") || len(stub.calls) == 0 {
		t.Fatalf("unexpected run output: %q calls=%d", out.String(), len(stub.calls))
	}

	out.Reset()
	if err := manageSchedules(ctx, home, []string{"delete", id}, stub, &out); err != nil {
		t.Fatalf("delete failed: %v", err)
	}
}

func TestStoredModesAreTheOnesARunUnderstands(t *testing.T) {
	home := t.TempDir()
	add := []string{"add", "--name", "n", "--prompt", "p", "--project", t.TempDir()}
	schedule := func(args ...string) (string, error) {
		var out strings.Builder
		err := manageSchedules(t.Context(), home, args, nil, &out)
		return out.String(), err
	}
	created, err := schedule(append(add, "--interval", "5m")...)
	if err != nil {
		t.Fatal(err)
	}
	id := strings.Fields(created)[2]
	for mode, want := range map[string]usecase.Submit{
		"": {}, "default": {Permission: policy.Default}, "plan": {Plan: true}, "auto": {Permission: policy.Auto},
		"accept-edits": {Permission: policy.AcceptEdits}, "accept_edits": {Permission: policy.AcceptEdits}, "acceptEdits": {Permission: policy.AcceptEdits}, "edits": {Permission: policy.AcceptEdits},
		"workspace-write": {Permission: policy.WorkspaceWrite}, "workspace_write": {Permission: policy.WorkspaceWrite},
		"full-access": {Permission: policy.Bypass}, "full_access": {Permission: policy.Bypass}, "bypassPermissions": {Permission: policy.Bypass}, "bypass": {Permission: policy.Bypass}, "Dangerous": {Permission: policy.Bypass},
	} {
		if err := checkMode(mode); err != nil {
			t.Error(err)
		}
		stub := &stubHost{}
		if _, err := (automation.HostDispatcher{Host: stub}).Dispatch(t.Context(), automation.DispatchRequest{Mode: mode}); err != nil {
			t.Fatal(err)
		}
		if got := stub.calls[0].Submit; got.Permission != want.Permission || got.Plan != want.Plan {
			t.Errorf("mode %q runs as %q plan=%v", mode, got.Permission, got.Plan)
		}
	}
	for _, args := range [][]string{append(add, "--interval", "5m", "--mode", "yolo"), {"edit", id, "--mode", "yolo"}} {
		if _, err := schedule(args...); err == nil || !strings.Contains(err.Error(), "full-access") {
			t.Error(args, err)
		}
	}
	if err := manageWebhooks(t.Context(), home, append(add, "--mode", "yolo"), nil, io.Discard); err == nil || !strings.Contains(err.Error(), "full-access") {
		t.Error(err)
	}
	for _, op := range []string{"add", "edit"} {
		if help, _ := schedule(op, "--help"); !strings.Contains(help, "workspace-write") {
			t.Error(op, help)
		}
	}
}

func TestCronMeansTheTimeZoneOfTheMachine(t *testing.T) {
	w := setup(t)
	// A process of its own, since servers of other tests may still read time.Local.
	cmd := w.cmd(t.Context(), "schedule", "add", "--name", "n", "--prompt", "p", "--project", w.dir, "--cron", "0 9 * * *")
	cmd.Env = append(cmd.Env, "TZ=Asia/Tokyo")
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "T09:00:00+09:00") {
		t.Fatalf("next run = %q (%v), want 9:00 local time", out, err)
	}
}
