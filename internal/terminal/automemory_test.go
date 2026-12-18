package terminal

import (
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/host"
)

func TestToolOptIns(t *testing.T) {
	for _, tt := range []struct {
		arg                           string
		enabled, write, threads, skip bool
	}{
		{"--memory-write", true, true, false, false}, {"--mcp", true, false, false, false},
		{"--read-threads", true, false, true, false}, {"--no-memory", false, false, false, true},
	} {
		q, _, err := parse(nil, strings.Fields("thread send "+tt.arg+" id ask"))
		a := q.Submit
		if err != nil || a.MCP != tt.enabled || a.WriteMemory != tt.write || a.IncludeMemory != tt.write || a.ReadThreads != tt.threads || a.SkipMemory != tt.skip {
			t.Fatal(q, err)
		}
	}
	for _, v := range []string{"on", "off"} {
		q, err := noteCommand("/w", "auto "+v)
		if err != nil || q.Op != host.AutoMemory || q.Enable != (v == "on") {
			t.Fatal(q, err)
		}
	}
}
