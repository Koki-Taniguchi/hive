package terminal

import (
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/activity"
)

func TestServiceCallLine(t *testing.T) {
	for _, ansi := range []bool{true, false} {
		c := Client{Interactive: ansi, ANSI: ansi, Verbose: true, Width: func() int { return 100 }}
		for input, want := range map[string]string{"Google Drive: search_files": "Google Drive: search_files", "": "hive · service_call (MCP)"} {
			var out strings.Builder
			for _, state := range []activity.State{activity.Running, activity.Completed} {
				c.progress(&out, activity.Event{Item: activity.Item{Number: 1, Kind: activity.MCP, State: state}, Tool: "mcp__hive__service_call", Input: input})
			}
			if got := out.String(); strings.Count(got, want) != 2 || input != "" && strings.Contains(got, "MCP") {
				t.Errorf("%q", got)
			}
		}
	}
}
