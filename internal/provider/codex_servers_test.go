package provider

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

// Codex merges a server with the user's own entry of that name and rejects its
// whole configuration when one has a link and the other a command.
func TestCodexServerNamesOfTheUser(t *testing.T) {
	r := request()
	r.Servers = &agent.ToolSet{Servers: map[string]agent.ToolCommand{}}
	for _, name := range []string{"docs", "hive-docs", "hive", "local", "free"} {
		r.Servers.Servers[name] = agent.ToolCommand{Command: "/bin/hive", Args: []string{name}}
	}
	var asked []string
	h := agent.Hooks{Confirm: func(a agent.Approval) agent.Decision {
		asked = append(asked, a.Action)
		return agent.Decision{Allow: true}
	}}
	f := script(`{"id":1,"result":{}}{"id":2,"result":{"config":{"features":{"plugins":false,"apps":false,"skill_mcp_dependency_install":false},"mcp_servers":{"docs":{"url":"private"},"hive-docs":{"url":"private"},"hive":{"url":"private"},"local":{"url":null,"command":"theirs"},"unused":{"command":"theirs"}}}}}` +
		`{"id":3,"result":{"thread":{"id":"x"}}}{"id":4,"result":{"turn":{"id":"t"}}}` +
		`{"id":"e","method":"mcpServer/elicitation/request","params":{"threadId":"x","turnId":"t","serverName":"hive-hive-docs","mode":"form","_meta":{"codex_approval_kind":"mcp_tool_call","tool_name":"find","tool_params":{}}}}` +
		// hive asks about this one itself.
		`{"id":"s","method":"mcpServer/elicitation/request","params":{"threadId":"x","turnId":"t","serverName":"hive-hive","mode":"form","_meta":{"codex_approval_kind":"mcp_tool_call","tool_name":"service_call","tool_params":{}}}}` +
		`{"method":"item/completed","params":{"threadId":"x","turnId":"t","item":{"id":"m","type":"mcpToolCall","server":"hive-hive","tool":"memory_read","status":"completed"}}}` +
		`{"method":"turn/completed","params":{"threadId":"x","turn":{"id":"t","status":"completed"}}}`)
	var out answer
	if err := codexRun(f, r, h, &out); err != nil {
		t.Fatal(err)
	}
	config := f.sent[3]["params"].(object)["config"]
	want := `{"mcp_servers":{"docs":{"enabled":false},` +
		`"free":{"args":["free"],"command":"/bin/hive","enabled":true},` +
		`"hive":{"enabled":false},"hive-docs":{"enabled":false},` +
		`"hive-hive":{"args":["hive"],"command":"/bin/hive","enabled":true,"omit_tools_from":["deferred"]},` +
		`"hive-hive-docs":{"args":["docs"],"command":"/bin/hive","enabled":true},` +
		`"hive-hive-hive-docs":{"args":["hive-docs"],"command":"/bin/hive","enabled":true},` +
		`"local":{"args":["local"],"command":"/bin/hive","enabled":true},"unused":{"enabled":false}}}`
	if got := string(mustJSON(config)); got != want {
		t.Error(got)
	}
	if len(asked) != 1 || asked[0] != "codex mcp__docs__find" {
		t.Error("asked about another server:", asked)
	}
	if items := string(mustJSON(out.trace.Close())); !strings.Contains(items, "mcp__hive__memory_read") {
		t.Error("lost the name of hive's own tool:", items)
	}
}

func TestCodexTrustsOnlyTheServersOfHive(t *testing.T) {
	for _, tc := range []struct {
		server         string
		plan, readOnly bool
		asked          int
	}{
		{"hive-docs", false, false, 1},
		{"docs", false, false, 0}, // the user's own
		{"hive-docs", true, false, 0},
		{"hive-docs", false, true, 0},
		{codexAppServer, true, false, 1},
	} {
		asked := 0
		r := request()
		r.Plan, r.ReadOnly = tc.plan, tc.readOnly
		s := codexTurn{req: r, thread: "t", turn: "T", servers: map[string]string{"hive-docs": "docs", codexAppServer: codexAppServer}, hooks: agent.Hooks{Confirm: func(agent.Approval) agent.Decision { asked++; return agent.Decision{Allow: true} }}}
		got, _ := s.approval(packet{Method: "mcpServer/elicitation/request", Params: json.RawMessage(`{"threadId":"t","turnId":"T","serverName":"` + tc.server + `","mode":"form","_meta":{"codex_approval_kind":"mcp_tool_call","tool_name":"find","tool_params":{}}}`)})
		if accepted := strings.Contains(string(mustJSON(got)), "accept"); asked != tc.asked || accepted != (tc.asked == 1) {
			t.Error(tc, asked, got)
		}
	}
}

// Codex would save the project as trusted because it may write to the copy.
func TestCodexDoesNotTrustADisposableCopy(t *testing.T) {
	for disposable, want := range map[bool]string{
		false: `{"mcp_servers":{}}`,
		true:  `{"mcp_servers":{},"projects":{"/workspace":{"trust_level":"untrusted"}}}`,
	} {
		r := request()
		r.Disposable = disposable
		f := script(`{"id":1,"result":{}}{"id":2,"result":{"config":{"features":{"plugins":false,"apps":false,"skill_mcp_dependency_install":false},"mcp_servers":{}}}}`)
		_ = codexRun(f, r, agent.Hooks{}, &answer{})
		if got := string(mustJSON(f.sent[3]["params"].(object)["config"])); got != want {
			t.Error(got)
		}
	}
}
