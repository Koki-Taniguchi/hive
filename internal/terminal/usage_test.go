package terminal

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/meter"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestUsageArgs(t *testing.T) {
	for _, v := range []struct {
		args        string
		interactive bool
	}{
		{"--since 1h", false}, {"--model opus", false}, {"--since 7d abc", true},
		{"--json", true}, {"--help", true}, {"--all", false}, {"--since", false}, {"a b", false},
	} {
		if _, _, err := usageRequest(strings.Fields(v.args), "old", v.interactive, ""); err == nil {
			t.Fatal(v)
		}
	}
	q, m, err := usageRequest([]string{"--since", "24h"}, "cur", true, "")
	if m || err != nil || q.Thread != "cur" || q.Period != "24h" {
		t.Fatal(q, m, err)
	}
	q, m, err = usageRequest([]string{"--json", "--since", "7d", "--model", "opus", "id"}, "", false, "")
	if !m || err != nil || q.Thread != "id" || q.Period != "7d" || q.Model != "opus" {
		t.Fatal(q, m, err)
	}
}

func TestUsageCannotMixWindowsAccountsOrThreads(t *testing.T) {
	q := host.Request{Op: host.Usage, Period: "7d"}
	r := host.Response{Report: &meter.Report{Period: "7d"}}
	if !responseMatches(q, r) || responseMatches(q, host.Response{}) {
		t.Fatal("period")
	}
	r.Report.Period = "30d"
	if responseMatches(q, r) {
		t.Fatal("other period")
	}
	r.Report.Period = "7d"
	row := usecase.Observation{Thread: "th", Target: policy.Target{Provider: "claude"}}
	r.Usage = []usecase.Observation{row, row}
	if responseMatches(q, r) {
		t.Fatal("overlapping replies")
	}
	q.Period = ""
	if responseMatches(q, r) {
		t.Fatal("unrequested report")
	}
	r.Report = nil
	for _, scope := range []host.Request{{Op: host.Usage, Thread: "th"}, {Op: host.Usage, Provider: "claude"}} {
		if !responseMatches(scope, r) {
			t.Fatal(scope)
		}
		r.Usage[1] = usecase.Observation{Thread: "elsewhere", Target: policy.Target{Provider: "pi"}}
		if responseMatches(scope, r) || !responseMatches(q, r) {
			t.Fatal("scope", scope)
		}
		r.Usage[1] = row
	}
}

func TestUsageMatchesTheConfiguredProviderName(t *testing.T) {
	q := host.Request{Op: host.Usage, Provider: "antigravity"}
	r := host.Response{Usage: []usecase.Observation{{Target: policy.Target{Provider: "agy"}}}}
	if !responseMatches(q, r) {
		t.Fatal("long provider name")
	}
	q.Provider = "codex"
	if responseMatches(q, r) {
		t.Fatal("wrong provider")
	}
}

func TestReportDistinguishesUnpricedAndUnknownUsage(t *testing.T) {
	start := time.Date(2026, 4, 2, 15, 0, 0, 0, time.Local)
	end := start.Add(24 * time.Hour)
	v := meter.Report{Period: "24h", From: start, Until: end, Rows: []meter.Group{
		{Provider: "pi", Profile: "short", Turns: 2},
		{Provider: "codex", Model: "m", Profile: "long-enough", Turns: 1, Measured: 1, Tokens: 15, Detailed: 1, Breakdown: meter.Tokens{Input: 7, Output: 5, Read: 2, Write: 1}},
	}}
	var buf strings.Builder
	renderReport(&buf, v)
	want := "24h  " + start.Format(time.RFC3339) + " .. " + end.Format(time.RFC3339) + "\n" +
		"pi/default  [short]  ? tokens  measured 0/2 turns\n" +
		"codex/m  [long-eno]  15 tokens  measured 1/1 turns\n" +
		"  breakdown 1  in 7  out 5  cache-read 2  cache-write 1\n"
	if buf.String() != want {
		t.Fatalf("got %q want %q", buf.String(), want)
	}
	buf.Reset()
	v.Period = "\x1b]52;\n"
	renderReport(&buf, v)
	if !strings.HasPrefix(buf.String(), "�]52;\\n  ") {
		t.Fatal(buf.String())
	}
}

func TestPeriodReport(t *testing.T) {
	pct, usd := 30.0, 0.0078
	v := meter.Report{Period: "7d", Rows: []meter.Group{
		{Provider: "claude", Profile: "0123456789", Model: "opus", Tokens: 12, Turns: 1, Measured: 1, Detailed: 1, Breakdown: meter.Tokens{Input: 7, Read: 3, Output: 2}, CachePercent: &pct, APIUSD: &usd},
		{Provider: "pi", Profile: "xyz", Turns: 1},
		{Provider: "codex", Turns: 1, Measured: 1, Detailed: 1},
	}}
	calls := 0
	api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		if q.Op != host.Usage || q.Thread != "" || q.Period != "7d" {
			t.Fatal(q)
		}
		calls++
		return host.Response{Report: &v}, nil
	})
	n, out, e := client(t, api, "/usage --all --since 7d\n/exit\n", true)
	if n != 0 || calls != 1 {
		t.Fatal(n, out, e)
	}
	for _, want := range []string{"claude/opus  [01234567]", "12 tokens", "hit 30.0%", "$0.007800", "billing", "pi/default", "? tokens", "0 tokens", "breakdown 1"} {
		if !strings.Contains(out, want) {
			t.Fatal(out, want)
		}
	}
	n, out, e = client(t, api, "", false, "usage", "--json", "--since", "7d")
	if n != 0 || calls != 2 || !strings.Contains(out, `"estimated_api_usd":0.0078`) {
		t.Fatal(n, out, e)
	}
	var b bytes.Buffer
	renderReport(&b, meter.Report{})
	if !strings.Contains(b.String(), "No usage records") {
		t.Fatal(b.String())
	}
	b.Reset()
	renderUsage(&b, usecase.Observation{Target: policy.Target{Provider: "claude", Model: "alias"}, Usage: agent.Usage{Model: "model-id"}}, time.Time{})
	if !strings.Contains(b.String(), "claude/model-id") {
		t.Fatal(b.String())
	}
}
func TestRefreshScopeAndMessages(t *testing.T) {
	for _, tc := range []struct {
		args, current, provider string
		interactive             bool
	}{
		{"--all --refresh", "pi", "", false}, {"--refresh", "claude", "claude", true}, {"--refresh", "", "codex", false},
		{"--refresh --provider pi", "agy", "pi", true}, {"--refresh --all", "codex", "", true},
	} {
		q, m, err := usageRequest(strings.Fields(tc.args), "private", tc.interactive, tc.current)
		if m || err != nil || !q.Refresh || q.Thread != "" || q.Provider != tc.provider {
			t.Fatal(q, m, err)
		}
	}
	for _, bad := range []string{"--refresh --since 7d", "--refresh --all --provider pi", "--provider agy t", "--refresh t", "--all --refresh a"} {
		if _, _, err := usageRequest(strings.Fields(bad), "", false, ""); err == nil {
			t.Fatal(bad)
		}
	}
	called := false
	n, msg, e := client(t, func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		called = true
		if q.Provider != "agy" || q.Op != host.Usage || q.Thread != "" || !q.Refresh {
			t.Fatal(q)
		}
		return host.Response{}, nil
	}, "/usage --refresh\n/exit\n", true, "--provider", "agy")
	if n != 0 || !called {
		t.Fatal(n, msg, e)
	}
	var b bytes.Buffer
	now := time.Unix(150000, 0)
	past := now.Add(-time.Hour)
	ok, count := true, int64(0)
	v := usecase.Observation{Check: "updated", AccountAt: now, Allowed: &ok, Resets: &count, LimitsAt: now, Usage: agent.Usage{Limits: []agent.Quota{{Name: "week", UsedPercent: 100, ResetsAt: &past}, {Name: "daily", UsedPercent: 100}}}}
	renderUsage(&b, v, now)
	v.Check = "busy"
	ok = false
	renderUsage(&b, v, now)
	for _, want := range []string{"update in progress", "available", "unavailable", "reset credits 0", "quota fetched", "limit reached", "past reset time"} {
		if !strings.Contains(b.String(), want) {
			t.Fatal(want, b.String())
		}
	}
}

func TestGroupedUsageArgs(t *testing.T) {
	for _, tc := range []struct {
		args                          string
		interactive                   bool
		thread, period, group, filter string
	}{
		{"--group-by project", false, "", "all", "project", ""},
		{"--group-by session --model m id", false, "id", "all", "session", "m"},
		{"--group-by project --since 7d", false, "", "7d", "project", ""},
		{"--since all", false, "", "all", "", ""},
		{"--group-by session", true, "cur", "all", "session", ""},
		{"--all --group-by project", true, "", "all", "project", ""},
	} {
		q, _, err := usageRequest(strings.Fields(tc.args), "cur", tc.interactive, "codex")
		want := host.Request{Op: host.Usage, Thread: tc.thread, Period: tc.period, GroupBy: tc.group, Model: tc.filter}
		if err != nil || !reflect.DeepEqual(q, want) {
			t.Fatal(tc.args, q, err)
		}
	}
	for _, bad := range []string{"--group-by", "--group-by model", "--group-by project --refresh", "--group-by project --provider pi", "--all --group-by project", "--group-by project --since 1h"} {
		if _, _, err := usageRequest(strings.Fields(bad), "", false, ""); err == nil {
			t.Fatal(bad)
		}
	}
	q := host.Request{Op: host.Usage, Period: "all", GroupBy: "project"}
	if !responseMatches(q, host.Response{Report: &meter.Report{Period: "all", GroupBy: "project"}}) ||
		responseMatches(q, host.Response{Report: &meter.Report{Period: "all"}}) {
		t.Fatal("an ungrouped reply must not pass for a grouped one")
	}
}

func TestGroupedReportOutput(t *testing.T) {
	end := time.Date(2026, 4, 2, 15, 0, 0, 0, time.Local)
	usd := 0.5
	v := meter.Report{Period: "all", GroupBy: "project", Until: end, Rows: []meter.Group{
		{Provider: "pi", Profile: "p", Turns: 1},
		{Project: "/a\x1b", Provider: "claude", Model: "m", Profile: "p", Turns: 2, Measured: 1, Tokens: 15, Detailed: 1, Breakdown: meter.Tokens{Input: 10, Output: 5}, APIUSD: &usd},
		{Project: "/a\x1b", Provider: "codex", Model: "m", Profile: "p", Turns: 1, Measured: 1, Tokens: 9},
	}}
	head := "all  until " + end.Format(time.RFC3339) + "\n"
	check := func(want string) {
		t.Helper()
		var b strings.Builder
		renderReport(&b, v)
		if b.String() != head+want {
			t.Fatalf("got %q want %q", b.String(), head+want)
		}
	}
	check("unknown project\n" +
		"  pi/default  [p]  ? tokens  measured 0/1 turns\n    in ?  out ?\n" +
		"/a�\n" +
		"  claude/m  [p]  15 tokens  measured 1/2 turns\n    breakdown 1  in 10  out 5  cache-read 0  cache-write 0\n    est. API $0.500000\n" +
		"  codex/m  [p]  9 tokens  measured 1/1 turns\n    in ?  out ?\n" +
		"Estimated API cost is based on configured prices and may differ from your plan billing.\n")
	v.GroupBy = "session"
	v.Rows = []meter.Group{
		{Project: "/a", Session: "one", Title: "fix\nit", Provider: "pi", Profile: "p", Turns: 1},
		{Project: "/a", Session: "two", Provider: "pi", Profile: "p", Turns: 1},
	}
	row := "  pi/default  [p]  ? tokens  measured 0/1 turns\n    in ?  out ?\n"
	check("[one]  fix\\nit  /a\n" + row + "[two]  /a\n" + row)
}

func TestUsageTotals(t *testing.T) {
	row := func(provider, model, profile string, turns, measured int, tokens int64) meter.Group {
		return meter.Group{Provider: provider, Model: model, Profile: profile, Turns: turns, Measured: measured, Tokens: tokens}
	}
	reports := map[string][]meter.Group{
		"24h": {row("claude", "opus", "a", 1, 1, 705), row("codex", "", "b", 1, 0, 0)},
		"7d":  {row("claude", "opus", "a", 1, 1, 705), row("codex", "", "b", 2, 1, 2_000_000)},
		"30d": {
			row("agy", "x\x1b", "b", 1, 1, 0), row("claude", "opus", "a", 1, 1, 705), row("claude", "opus", "b", 2, 1, 12_000),
			row("codex", "", "b", 2, 1, 2_000_000), row("pi", "local", "p", 1, 0, 0),
		},
	}
	var asked []string
	var fail error
	api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		if q.Period == "" {
			return host.Response{}, nil
		}
		asked = append(asked, q.Period+q.Thread)
		return host.Response{Report: &meter.Report{Period: q.Period, Rows: reports[q.Period]}}, fail
	})
	const table = "                 24h    7d    30d\n" +
		"  codex/default    ?  2.0M   2.0M\n" +
		"  claude/opus    705   705  12.7k\n" +
		"  agy/x�           -     -      0\n" +
		"  pi/local         -     -      ?\n" +
		"  total          705  2.0M   2.0M\n" +
		"  3 turns without token counts are not included\n"
	for _, tc := range []struct{ args, scope, asked string }{
		{"usage", "all conversations", "24h 7d 30d"},
		{"usage th", "this conversation", "24hth 7dth 30dth"},
	} {
		asked = nil
		n, out, e := client(t, api, "", false, strings.Fields(tc.args)...)
		if want := "Tokens by model (" + tc.scope + ", including cached input)\n" + table; n != 0 || !strings.HasSuffix(out, want) || strings.Join(asked, " ") != tc.asked {
			t.Errorf("%s: %d, asked %q, %s\ngot\n%s\nwant\n%s", tc.args, n, asked, e, out, want)
		}
	}
	if _, out, _ := client(t, api, "/usage\n/exit\n", true); !strings.Contains(out, table) {
		t.Error(out)
	}
	for _, args := range []string{"usage --json", "usage --provider codex", "usage --since 7d"} {
		if n, out, e := client(t, api, "", false, strings.Fields(args)...); n != 0 || strings.Contains(out, "Tokens by model") {
			t.Error(args, n, out, e)
		}
	}
	if _, out, _ := client(t, api, "/status\n/exit\n", true); strings.Contains(out, "Tokens by model") {
		t.Error(out)
	}
	clear(reports)
	if n, out, e := client(t, api, "", false, "usage"); n != 0 || strings.Contains(out, "Tokens by model") {
		t.Error(n, out, e)
	}
	fail = errors.New("broken")
	if n, out, e := client(t, api, "", false, "usage"); n != 0 || !strings.Contains(out, "No usage records yet") || !strings.Contains(e, "tokens by model: broken") {
		t.Error(n, out, e)
	}
}
