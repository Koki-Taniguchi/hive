package provider

import (
	_ "embed"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

var (
	//go:embed testdata/start.txt
	startCases string
	//go:embed testdata/launch.txt
	launchCases string
	//go:embed testdata/service.txt
	serviceCases string
)

func TestStartRetriesMatchLean(t *testing.T) {
	rows := strings.Split(strings.TrimSpace(startCases), "\n")
	if len(rows) != 9 || rows[8] != "starts 3" || len(startRetries) != 2 {
		t.Fatal(rows, len(startRetries))
	}
	for _, row := range rows[:8] {
		failure := rpcFailure{Method: "turn/start", Code: -32602, rate: row[2] == '1'}
		if row[0] == '1' {
			failure.Method = "thread/start"
		}
		if row[1] == '1' {
			failure.Code = -32603
		}
		if got := failedToStart(failure); got != (row[4] == '1') {
			t.Error(row, got)
		}
	}
}

func TestLaunchesMatchLean(t *testing.T) {
	rows := strings.Split(strings.TrimSpace(launchCases), "\n")
	if len(rows) != 16 {
		t.Fatal(rows)
	}
	for _, row := range rows {
		r, f := request(), script("")
		r.Plan, r.ReadOnly = row[0] == '1', row[1] == '1'
		if row[2] == '1' {
			r.Permission = policy.Auto
		}
		if row[3] == '1' {
			r.Delegate = new(agent.Delegate)
		}
		if _, err := f.run(t, "codex", r, agent.Hooks{}); err == nil || (f.calls > 0) != (row[5] == '1') {
			t.Error(row, f.calls, err)
		}
	}
}

func TestServiceCallsMatchLean(t *testing.T) {
	rows := strings.Split(strings.TrimSpace(serviceCases), "\n")
	if len(rows) != 8 {
		t.Fatal(rows)
	}
	for _, row := range rows {
		input, tool := codexMail, "mail.send"
		if row[0] == '1' {
			tool = "mail.find"
		}
		if row[2] == '1' {
			input += `{"id":6,"result":{"content":[{"type":"text","text":"ok"}]}}`
		}
		f, conn, c := service(t, "codex", input)
		reply, err := conn.CallService(t.Context(), c, tool, json.RawMessage(`{"q":"spec"}`), func() bool { return row[1] == '1' })
		got := "failed"
		switch {
		case err == nil && reply.Text == "ok":
			got = "done"
		case errors.Is(err, agent.ErrServiceDeclined):
			got = "declined"
		case errors.Is(err, agent.ErrServiceUnclear):
			got = "unclear"
		}
		if sent := strings.Contains(string(mustJSON(f.sent)), `"q":"spec"`); got != row[4:] || sent != (got != "declined") {
			t.Error(row, got, sent, err)
		}
	}
}
