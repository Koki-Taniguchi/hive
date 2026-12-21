package terminal

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestStyleDisabledAndNoColor(t *testing.T) {
	for _, c := range []Client{{}, {ANSI: true, NoColor: true}} {
		st := c.style()
		if st.on {
			t.Fatal("style must be disabled")
		}
		if got := st.bold("x"); got != "x" {
			t.Fatal(got)
		}
		if got := st.provider("codex/o3"); got != "codex/o3" {
			t.Fatal(got)
		}
		if got := st.state("failed"); got != "failed" {
			t.Fatal(got)
		}
		if got := st.usageBar(50); got != "" {
			t.Fatal(got)
		}
		if got := st.diffText("+add\n-del"); got != "+add\n-del" {
			t.Fatal(got)
		}
		if got := st.prompt("new", "codex"); got != "[new codex] › " {
			t.Fatal(got)
		}
		if got := st.banner("/work", "codex", 80); got != "hive  /work  (/help for commands)\n" {
			t.Fatal(got)
		}
		if got := st.errorLine("bad"); got != "hive: bad" {
			t.Fatal(got)
		}
	}
}

func TestStyleColorsAndDiff(t *testing.T) {
	st := (Client{ANSI: true}).style()
	if !st.on {
		t.Fatal("expected ANSI style")
	}
	if st.wrap("31", "") != "" {
		t.Fatal("empty text should not be wrapped")
	}
	for _, tc := range []struct {
		in, wantCode string
	}{
		{"codex/gpt-5", "\033[32m"},
		{"claude/sonnet", "\033[35m"},
		{"agy/pro", "\033[36m"},
		{"antigravity", "\033[36m"},
		{"pi/model", "\033[33m"},
		{"other", "\033[34m"},
	} {
		if got := st.provider(tc.in); !strings.Contains(got, tc.wantCode) || !strings.Contains(got, tc.in) {
			t.Errorf("provider(%q) = %q", tc.in, got)
		}
	}
	for _, tc := range []struct {
		in, wantCode string
	}{
		{"failed", "\033[31m"},
		{"failed", "\033[31m"},
		{"rate-limited", "\033[31m"},
		{"waiting for approval", "\033[33m"},
		{"interrupted", "\033[33m"},
		{"running request=r1", "\033[36m"},
		{"running", "\033[36m"},
		{"done", "\033[32m"},
		{"completed", "\033[32m"},
		{"idle", "\033[2m"},
		{"custom", "custom"},
	} {
		if got := st.state(tc.in); !strings.Contains(got, tc.wantCode) {
			t.Errorf("state(%q) = %q", tc.in, got)
		}
	}
	for _, tc := range []struct {
		pct      float64
		wantCode string
		wantBar  string
	}{
		{0, "\033[32m", "[░░░░░░░░░░]"},
		{50, "\033[32m", "[█████░░░░░]"},
		{75, "\033[33m", "[████████░░]"},
		{95, "\033[31m", "[██████████]"},
		{120, "\033[31m", "[██████████]"},
		{-10, "\033[32m", "[░░░░░░░░░░]"},
	} {
		got := st.usageBar(tc.pct)
		if !strings.Contains(got, tc.wantCode) || !strings.Contains(got, tc.wantBar) {
			t.Errorf("usageBar(%.1f) = %q", tc.pct, got)
		}
	}
	diff := strings.Join([]string{
		"diff --git a/a.go b/a.go",
		"index 111..222 100644",
		"--- a/a.go",
		"+++ b/a.go",
		"@@ -1,2 +1,2 @@",
		"-old",
		"+new",
		" ctx",
	}, "\n")
	styled := st.diffText(diff)
	for _, want := range []string{
		"\033[1;36mdiff --git a/a.go b/a.go",
		"\033[1m--- a/a.go",
		"\033[1m+++ b/a.go",
		"\033[36m@@ -1,2 +1,2 @@",
		"\033[31m-old",
		"\033[32m+new",
		"\n ctx",
	} {
		if !strings.Contains(styled, want) {
			t.Errorf("diffText missing %q in %q", want, styled)
		}
	}
	if got := st.prompt("th1", "claude/opus +memory"); !strings.Contains(got, "\033[35mclaude/opus") || !strings.Contains(got, "\033[2m+memory") || !strings.Contains(got, "\033[1;36m›") {
		t.Fatal(got)
	}
	if got := st.banner("/repo", "claude/opus auto", 60); !strings.Contains(got, "\033[1;36m✻ hive") || !strings.Contains(got, "\033[35mclaude/opus\033[0m \033[2mauto") || !strings.Contains(got, "\033[1m/repo") {
		t.Fatal(got)
	}
	if got := st.errorLine("boom\x1b[31m"); !strings.Contains(got, "\033[1;31mhive:") || strings.Contains(got, "boom\x1b[31m") {
		t.Fatal(got)
	}
}

func TestStyledRenderingViews(t *testing.T) {
	var out, errOut strings.Builder
	c := Client{ANSI: true, Verbose: true, Out: &out, Err: &errOut}
	now := time.Unix(10_000, 0).Local()
	c.render(host.Inspect, host.Response{Output: "+added\n-removed"}, "")
	if !strings.Contains(out.String(), "\033[32m+added") || !strings.Contains(out.String(), "\033[31m-removed") {
		t.Fatal(out.String())
	}
	out.Reset()
	c.render(host.Usage, host.Response{Usage: []usecase.Observation{{
		Target: policy.Target{Provider: "codex", Profile: "1234567890"},
		Usage:  agent.Usage{Limits: []agent.Quota{{Name: "5h", UsedPercent: 40}}},
	}}}, "")
	if !strings.Contains(out.String(), "[████░░░░░░]") || !strings.Contains(out.String(), "\033[32m") {
		t.Fatal(out.String())
	}
	out.Reset()
	c.render(host.Status, host.Response{Status: &usecase.ThreadStatus{
		Thread: domain.Thread{ID: "t1", Target: policy.Target{Provider: "claude"}, Active: "r1"},
	}}, "")
	if !strings.Contains(out.String(), "\033[35mclaude") || !strings.Contains(out.String(), "\033[36mrunning") {
		t.Fatal(out.String())
	}
	out.Reset()
	c.render(host.List, host.Response{Threads: []domain.Thread{
		{ID: "t1", Title: "fix", Target: policy.Target{Provider: "agy"}, Updated: now},
	}}, "")
	if !strings.Contains(out.String(), "\033[36magy") || !strings.Contains(out.String(), "\033[2midle") {
		t.Fatal(out.String())
	}
	c.progress(&errOut, activity.Event{Item: activity.Item{Number: 1, Kind: activity.Command, State: activity.Failed}})
	if !strings.Contains(errOut.String(), "\033[31mfailed") {
		t.Fatal(errOut.String())
	}
	errOut.Reset()
	in := answers(t, "yes")
	dec := c.review(context.Background(), in, agent.Approval{Run: "r1", Action: agent.FileChangeAction, Details: "+line\n-old"})
	if !dec.Allow || !strings.Contains(errOut.String(), "\033[33m●\033[0m \033[1mEdit\033[0m  \033[2mapproval required · codex") || !strings.Contains(errOut.String(), "\033[32m+line") {
		t.Fatal(dec, errOut.String())
	}
	errOut.Reset()
	in2 := answers(t, "1")
	ans := c.ask(context.Background(), in2, agent.Question{Run: "r1", Origin: "claude", Header: "H", Text: "Q", Options: []agent.Option{{Label: "A", Description: "desc"}}})
	if len(ans) != 1 || ans[0] != "A" || !strings.Contains(errOut.String(), "\033[1;36m[Question r1 · claude]") {
		t.Fatal(ans, errOut.String())
	}

	// shortTarget compacts long model IDs cleanly while preserving custom names.
	for _, tc := range []struct{ in, want string }{
		{"codex", "codex"},
		{"codex/gpt-6.3-astra", "codex/astra"},
		{"codex/gpt-6.0-luna", "codex/luna"},
		{"agy/gemini-4-neon-high", "agy/neon"},
		{"agy/gemini-4-neon-xhigh", "agy/neon-xh"},
		{"agy/gemini-4-hydrogen-medium", "agy/hydrogen"},
		{"agy/gemini-4-hydrogen-low", "agy/hydrogen-lo"},
		{"pi/deepseek/deepseek-chat", "pi/deepseek"},
		{"claude/claude-opus-5-5", "claude/opus-5-5"},
		{"agy/gemini-4-pro", "agy/pro"},
		{"codex/gpt-5.4", "codex/5.4"},
		{"claude/opus", "claude/opus"},
	} {
		if got := shortTarget(tc.in); got != tc.want {
			t.Errorf("shortTarget(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
