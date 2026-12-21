package terminal

import (
	"github.com/Koki-Taniguchi/hive/internal/activity"
	"strings"
	"testing"
)

func TestLegacyToolRunsKeepFailuresAndOrder(t *testing.T) {
	var log activity.Log
	for i, k := range "cmmcccccfccmccmmmccm" {
		item := activity.Item{Number: i + 1, Kind: activity.Command, State: activity.Completed}
		if k == 'm' {
			item.Kind = activity.MCP
		}
		if k == 'f' {
			item.State = activity.Failed
			item.ExitCode = new(1)
		}
		log.Items = append(log.Items, item)
	}
	c := Client{ANSI: true, Interactive: true}
	var b strings.Builder
	c.pastActivity(&b, log, true)
	got := plainSelection(b.String())
	if want := "#1–8 Command ×6 · MCP ×2  done\n● #9 Command  failed · exit 1\n#10–20 Command ×6 · MCP ×5  done\n"; got != want {
		t.Fatalf("%q", got)
	}
	c.Verbose = true
	b.Reset()
	c.pastActivity(&b, log, true)
	if strings.Count(b.String(), "\n") != 20 {
		t.Fatal(b.String())
	}
}

func TestHistoryShowsOnlyDerivedSubjects(t *testing.T) {
	var tr activity.Trace
	tr.StartNamed("x", activity.Command, "Bash", "git diff -- extra-private")
	tr.End("x", activity.Command, activity.Completed, new(0), "", "private output")
	tr.EndNamed("y", activity.MCP, "mcp__hive__thread_read", activity.Completed, nil, "private", "private")
	tr.EndNamed("z", activity.Edit, "Edit", activity.Failed, nil, "dir/main.go", "private")
	log := tr.Close()
	for _, c := range []Client{{ANSI: true, Interactive: true}, {NoColor: true, Activity: "all"}, {Verbose: true}} {
		var b strings.Builder
		c.pastActivity(&b, log, true)
		got := plainSelection(b.String())
		for _, want := range []string{"Bash", "git diff", "hive · thread_read (MCP)", "main.go", "failed"} {
			if !strings.Contains(got, want) || strings.Contains(got, "private") {
				t.Fatal(want, got)
			}
		}
	}
	for _, mode := range []string{"none", "final", "failures"} {
		var b strings.Builder
		Client{Activity: mode}.pastActivity(&b, log, true)
		if strings.Contains(b.String(), "git diff") || strings.Contains(b.String(), "main.go") != (mode == "failures") {
			t.Fatal(b.String())
		}
	}
}
