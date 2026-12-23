package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExternalMCPCommands(t *testing.T) {
	w := setup(t)
	isolate(t, w)
	t.Chdir(w.dir)
	t.Setenv("HIVE_TEST_MCP_VALUE", "opaque-example-value")
	for _, tt := range []struct{ line, want string }{
		{"--help", "--scope"}, {"list", "No external MCP servers configured"},
		{"add --env TOKEN=HIVE_TEST_MCP_VALUE local -- tool --stdio", "local"},
		{"add web --scope user --url https://example.invalid/mcp --bearer-token-env-var HIVE_TEST_MCP_VALUE", "web"},
		{"add oauth --url https://example.invalid/mcp --oauth --oauth-scope read --client-id public", "oauth"},
		{"list --json", `"name":"local"`}, {"get local", "configured"}, {"get web --json", `"scope":"user"`},
		{"disable web", "disable"}, {"get web", "disabled"}, {"enable web", "enable"}, {"get web", "configured"},
		{"remove local", "remove"}, {"remove web --scope user", "remove"},
	} {
		out := invoke(t, 0, append([]string{"mcp"}, strings.Fields(tt.line)...)...)
		if !strings.Contains(out, tt.want) || strings.Contains(out, "opaque-example-value") {
			t.Fatal(tt, out)
		}
	}
	for _, line := range []string{"get missing", "add hive -- x", "add a --", "list -- x", "list --invalid", "bad", "add --env X --env X a -- x", "add --env KEY=secret! test -- x", "add --scope unset web -- p", "list a", "add --env X a b -- x", "add name x -- y", "remove unknown", "add --env X demo -- x --password=something", "add no endpoint"} {
		invoke(t, 1, append([]string{"mcp"}, strings.Fields(line)...)...)
	}
	invoke(t, 0, "mcp", "add", "--env", "KEY", "file", "--", "tool")
	file := filepath.Join(os.Getenv("HIVE_HOME"), "mcp.json")
	raw, err := os.ReadFile(file)
	if err != nil || strings.Contains(string(raw), "opaque-example-value") || !strings.Contains(string(raw), "${KEY}") {
		t.Fatal(err)
	}
	if err = os.WriteFile(file, []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	invoke(t, 1, "mcp", "list")
	t.Setenv("HIVE_HOME", "relative")
	invoke(t, 1, "mcp", "list")
}
