package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestStoppedAtLimitAcrossProcesses(t *testing.T) {
	w := setup(t)
	raw := w.run(t, "", 1, "thread", "start", "--request-id", "root", "--json", "out-of-quota")
	var r usecase.Outcome
	if err := json.Unmarshal([]byte(raw), &r); err != nil || r.Turn.Status != domain.Failed || r.Turn.Reply.Usage.Limit == nil || r.Turn.Reply.Usage.Limit.Kind != agent.UsageLimit || strings.Contains(raw, "diagnostic-for-test") {
		t.Fatal(raw, err)
	}
	for _, cmd := range []string{"thread show root", "thread status root", "usage root"} {
		out := w.run(t, "", 0, strings.Fields(cmd)...)
		if !strings.Contains(out, "usage limit") || !strings.Contains(out, "codex/5h") || !strings.Contains(out, time.Unix(4070908800, 0).Local().Format(time.RFC3339)) || strings.Contains(out, "diagnostic-for-test") {
			t.Fatal(cmd, out)
		}
	}
	if v := w.run(t, "", 0, "thread", "list"); !strings.Contains(v, "rate-limited") {
		t.Fatal(v)
	}
	w.run(t, "", 0, "thread", "snooze", "root", "reset")
	if v := w.run(t, "", 0, "thread", "list", "--json"); strings.TrimSpace(v) != "[]" {
		t.Fatal(v)
	}
	if v := w.run(t, "", 0, "--resume", "root", "-p", "after-stop"); !strings.Contains(v, "echo after-stop") {
		t.Fatal(v)
	}
	if v := w.run(t, "", 0, "thread", "status", "root"); strings.Contains(v, "usage limit") {
		t.Fatal(v)
	}
	w.run(t, "", 1, "thread", "snooze", "root", "reset")
}
