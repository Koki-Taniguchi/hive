package main

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/meter"
)

func TestUsageOnResumedConversation(t *testing.T) {
	w := setup(t)
	isolate(t, w)
	t.Chdir(w.dir)
	invoke(t, 0, "thread", "start", "--request-id", "abc", "--model", "test", "--json", "hi")
	invoke(t, 0, "-c", "-p", "more")
	args := []string{"usage", "--since", "24h", "--model", "test", "--json", "abc"}
	get := func() meter.Group {
		t.Helper()
		var v meter.Report
		raw := invoke(t, 0, args...)
		if err := json.Unmarshal([]byte(raw), &v); err != nil || len(v.Rows) != 1 {
			t.Fatal(err, raw)
		}
		return v.Rows[0]
	}
	g := get()
	if g.APIUSD != nil || g.Tokens != 76 || g.Turns != 2 || g.Breakdown != (meter.Tokens{Input: 40, Read: 20, Output: 16}) || g.CachePercent == nil || math.Abs(*g.CachePercent-100.0/3) > 1e-9 {
		t.Fatal(g)
	}
	path := filepath.Join(w.dir, "store", "pricing.json")
	put := func(text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	put(`{"models":{"codex/test":{"input":2,"cache_read":0.5,"output":10}}}`)
	if g = get(); g.APIUSD == nil || math.Abs(*g.APIUSD-0.00025) > 1e-10 {
		t.Fatal(g)
	}
	put(`{"models":{"codex/test":{"input":2}}}`)
	if g = get(); g.APIUSD != nil {
		t.Fatal(g)
	}
	put(`{"models":{"codex/test":{"input":-1}}}`)
	if got := invoke(t, 1, args...); !strings.Contains(got, "pricing.json") {
		t.Fatal(got)
	}
	put("bad")
	invoke(t, 1, args...)
	if got := invoke(t, 0, "usage", "abc"); !strings.Contains(got, "turn 38") || strings.Contains(got, "Tokens by model") {
		t.Fatal(got)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if got := invoke(t, 0, "usage", "abc"); !strings.Contains(got, "\n  codex/test   76  76   76\n  total        76  76   76\n") {
		t.Fatal(got)
	}
}
func TestRefreshAllDoesNotCreateConversations(t *testing.T) {
	w := setup(t)
	for _, name := range []string{"claude", "agy", "pi"} {
		if err := os.Symlink(filepath.Join(w.bin, "codex"), filepath.Join(w.bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	raw := w.run(t, "", 0, "usage", "--refresh", "--all")
	for _, want := range []string{"unavailable", "reset credits 0", "left 40.0%", "codex/5h", "limit reached", "no quota data in response", "does not support"} {
		if !strings.Contains(raw, want) {
			t.Fatal(want, raw)
		}
	}
	if got := w.run(t, "", 0, "thread", "list", "--json"); strings.TrimSpace(got) != "[]" {
		t.Fatal(got)
	}
	data, err := os.ReadFile(filepath.Join(w.dir, "store", "transactions.jsonl"))
	if err != nil || strings.Count(string(data), "\n") != 1 || strings.Contains(string(data), "omit-this-user") {
		t.Fatal(string(data), err)
	}
	if err := os.Remove(filepath.Join(w.bin, "codex")); err != nil {
		t.Fatal(err)
	}
	raw = w.run(t, "", 0, "usage", "--provider", "codex", "--refresh", "--json")
	if !strings.Contains(raw, `"refresh":"not_installed"`) || !strings.Contains(raw, "codex/5h") || strings.Contains(raw, "gemini") {
		t.Fatal(raw)
	}
	raw = w.run(t, "", 0, "usage")
	if !strings.Contains(raw, "gemini-weekly") || !strings.Contains(raw, "codex/5h") || strings.Contains(raw, "0001-") {
		t.Fatal(raw)
	}
	after, err := os.ReadFile(filepath.Join(w.dir, "store", "transactions.jsonl"))
	if err != nil || string(data) != string(after) {
		t.Fatal("failed refresh overwrote a reading", err)
	}
}

func TestGroupedUsageKeepsWorktreeInItsProject(t *testing.T) {
	w := setup(t)
	project := gitProject(t, w)
	invoke(t, 0, "thread", "start", "--request-id", "plain", "--model", "test", project, "hi")
	invoke(t, 0, "thread", "start", "--worktree", "--request-id", "tree", "--model", "test", project, "hi")
	report := func(args ...string) meter.Report {
		t.Helper()
		raw := invoke(t, 0, append([]string{"usage", "--json"}, args...)...)
		var v meter.Report
		if err := json.Unmarshal([]byte(raw), &v); err != nil || v.Period != "all" || strings.Contains(raw, `"from"`) {
			t.Fatal(err, raw)
		}
		return v
	}
	v := report("--group-by", "project")
	if v.GroupBy != "project" || len(v.Rows) != 1 || v.Rows[0].Project != project || v.Rows[0].Turns != 2 || v.Rows[0].Breakdown.Output == 0 {
		t.Fatal(v)
	}
	v = report("--group-by", "session")
	if len(v.Rows) != 2 || v.Rows[0].Session != "plain" || v.Rows[1].Session != "tree" || v.Rows[1].Project != project {
		t.Fatal(v)
	}
	if v = report("--group-by", "session", "tree"); len(v.Rows) != 1 || v.Rows[0].Session != "tree" {
		t.Fatal(v)
	}
	if out := invoke(t, 0, "usage", "--group-by", "project"); !strings.Contains(out, "\n"+project+"\n  codex/test") {
		t.Fatal(out)
	}
}
