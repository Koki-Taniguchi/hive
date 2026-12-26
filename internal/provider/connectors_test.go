package provider

import (
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

const (
	driveURL   = "https://drive.example/mcp"
	claudeInit = `{"type":"control_response","response":{"request_id":"init","subtype":"success","response":{}}}`
	hiveServer = `{"name":"hive","status":"connected","scope":"dynamic","config":{"type":"stdio"}}`
)

func claudeStatus(servers ...string) string {
	return `{"type":"control_response","response":{"request_id":"mcp-status","subtype":"success","response":{"mcpServers":[` + strings.Join(servers, ",") + `]}}}`
}

func proxied(name, status, url string) string {
	return `{"name":"claude.ai ` + name + `","status":"` + status + `","scope":"claudeai","config":{"type":"claudeai-proxy","url":"` + url + `"}}`
}

func withDrive() agent.Request {
	r := request()
	r.Connectors = []agent.Connector{{ID: driveURL, Name: "Drive"}}
	r.Servers = &agent.ToolSet{Servers: map[string]agent.ToolCommand{"hive": {Command: "/hive", Args: []string{"mcp"}}}}
	return r
}

func TestClaudeConnectorArguments(t *testing.T) {
	r := withDrive()
	args := claudeArgs(r)
	want := `{"allowedMcpServers":[{"serverCommand":["/hive","mcp"]},{"serverUrl":"` + driveURL + `"}],"permissions":{"ask":["mcp__claude_ai_*"]}}`
	if i := slices.Index(args, "--settings"); i < 0 || args[i+1] != want || slices.Contains(args, "--strict-mcp-config") || !slices.Contains(args, "--disable-slash-commands") {
		t.Fatal(args)
	}
}

func TestClaudeWaitsForConnectors(t *testing.T) {
	users := func(input string) (int, error) {
		w := script(input)
		err := claudeRun(w, withDrive(), agent.Hooks{}, &answer{})
		n := 0
		for _, msg := range w.sent {
			if msg["type"] == "user" {
				n++
			}
		}
		return n, err
	}
	synctest.Test(t, func(t *testing.T) {
		for _, status := range []string{"connected", "needs-auth", "failed"} {
			n, err := users(claudeInit + claudeStatus(hiveServer) + claudeStatus(hiveServer, proxied("Drive", "pending", driveURL)) + claudeStatus(hiveServer, proxied("Drive", status, driveURL)))
			if n != 1 || !errors.Is(err, io.EOF) {
				t.Fatal(status, n, err)
			}
		}
		// Not in the account any more: go on without it.
		if n, err := users(claudeInit + strings.Repeat(claudeStatus(hiveServer), 60)); n != 1 {
			t.Fatal(n, err)
		}
		if n, _ := users(claudeInit + strings.Repeat(claudeStatus(hiveServer), 5)); n != 0 {
			t.Fatal("did not wait")
		}
		for _, bad := range []string{
			claudeStatus(proxied("Drive", "connected", driveURL), proxied("Mail", "connected", "https://mail.example/mcp")),
			claudeStatus(`{"name":"own","status":"pending","scope":"user","config":{"type":"stdio"}}`),
			`{"type":"control_response","response":{"request_id":"mcp-status","subtype":"error"}}`,
			`{"type":"control_response","response":{"request_id":"mcp-status","subtype":"success","response":{}}}`,
			`{"type":"control_response","response":{"request_id":"mcp-status","subtype":"success","response":null}}`,
			`{"type":"control_response","response":{"request_id":"mcp-status","subtype":"success"}}`,
			"",
		} {
			if n, err := users(claudeInit + bad); n != 0 || err == nil || bad != "" && errors.Is(err, io.EOF) {
				t.Fatal(bad, n, err)
			}
		}
	})
}

// Reading needs no answer. Everything else does, also when prompts are skipped.
func TestClaudeAsksBeforeAConnectorChangesSomething(t *testing.T) {
	drive := `{"name":"claude.ai Drive (work)","status":"connected","config":{"type":"claudeai-proxy","url":"` + driveURL + `"},"tools":[{"name":"find","annotations":{"readOnly":true}},{"name":"share","annotations":{"destructive":true}},{"name":"plain"}]}`
	own := `{"name":"hive","status":"connected","tools":[{"name":"read","annotations":{"readOnly":true}}]}`
	ask := func(tool string) string {
		return `{"type":"control_request","request_id":"r","request":{"subtype":"can_use_tool","tool_name":"` + tool + `","input":{"q":1}}}`
	}
	r := withDrive()
	r.Permission = policy.Bypass
	for tool, prompted := range map[string]bool{"mcp__claude_ai_Drive__work___find": false, "mcp__claude_ai_Drive__work___share": true, "mcp__claude_ai_Drive__work___plain": true, "mcp__hive__read": true} {
		var asked []string
		w := script(claudeInit + claudeStatus(drive, own) + ask(tool))
		_ = claudeRun(w, r, agent.Hooks{Confirm: func(a agent.Approval) agent.Decision {
			asked = append(asked, a.Action)
			return agent.Decision{}
		}}, &answer{})
		reply := string(mustJSON(w.sent[len(w.sent)-1]))
		if (len(asked) == 1) != prompted || strings.Contains(reply, `"behavior":"allow"`) == prompted {
			t.Fatal(tool, asked, reply)
		}
	}
}

func TestCodexKeepsAppQuestionsWhenPromptsAreSkipped(t *testing.T) {
	r := request()
	r.Permission = policy.Bypass
	if codexAccessOf(r).approval != "never" {
		t.Fatal("changed a turn without apps")
	}
	r.Connectors = []agent.Connector{{ID: "mail"}}
	if a := codexAccessOf(r); a.approval != "on-request" || a.sandbox != "danger-full-access" || a.reviewer != "user" {
		t.Fatal(a)
	}
	asked := 0
	s := codexTurn{req: r, thread: "t", turn: "T", servers: map[string]string{codexAppServer: codexAppServer}, hooks: agent.Hooks{Confirm: func(agent.Approval) agent.Decision { asked++; return agent.Decision{} }}}
	got, _ := s.approval(packet{Method: "item/commandExecution/requestApproval", Params: json.RawMessage(`{"threadId":"t","turnId":"T","command":"ls"}`)})
	if string(mustJSON(got)) != `{"decision":"accept"}` || asked != 0 {
		t.Fatal(got, asked)
	}
	got, _ = s.approval(packet{Method: "mcpServer/elicitation/request", Params: json.RawMessage(`{"threadId":"t","turnId":"T","serverName":"codex_apps","mode":"form","_meta":{"codex_approval_kind":"mcp_tool_call","tool_name":"mail.send","tool_params":{}}}`)})
	if !strings.Contains(string(mustJSON(got)), "decline") || asked != 1 {
		t.Fatal(got, asked)
	}
	s.servers["docs"] = "docs"
	for name, action := range map[string]string{"docs": "accept", "unknown": "decline"} {
		got, _ = s.approval(packet{Method: "mcpServer/elicitation/request", Params: json.RawMessage(`{"threadId":"t","turnId":"T","serverName":"` + name + `","mode":"form","_meta":{"codex_approval_kind":"mcp_tool_call","tool_name":"find","tool_params":{}}}`)})
		if !strings.Contains(string(mustJSON(got)), action) || asked != 1 {
			t.Fatal(name, got, asked)
		}
	}
}

func TestCodexConnectors(t *testing.T) {
	const head = `{"id":1,"result":{}}{"id":2,"result":{"config":{"features":{"plugins":false,"skill_mcp_dependency_install":false,"apps":true},"mcp_servers":{"own":{}},"apps":{"_default":null,"other":{"enabled":true},"mail":{"enabled":false,"tools":{"send":{"approval_mode":"approve"}},"links":{"l":{}}}}}}}{"id":3,"result":{"thread":{"id":"t"}}}`
	r := request()
	r.Connectors = []agent.Connector{{ID: "mail", Name: "Mail"}}
	if args := codexArgs(r); !slices.Contains(args, "features.apps=true") || slices.Contains(args, "features.apps=false") || !slices.Contains(args, "features.plugins=false") {
		t.Fatal(args)
	}
	run := func(input string, r agent.Request) (*replay, error) {
		w := script(input)
		return w, codexRun(w, r, agent.Hooks{Confirm: func(agent.Approval) agent.Decision { return agent.Decision{Allow: true} }}, &answer{})
	}
	w, err := run(head+`{"id":4,"result":{"apps":[{"id":"mail","enabled":true},{"id":"other","enabled":false}]}}{"id":5,"result":{"turn":{"id":"T"}}}
{"id":"e","method":"mcpServer/elicitation/request","params":{"threadId":"t","turnId":"T","serverName":"codex_apps","mode":"form","_meta":{"codex_approval_kind":"mcp_tool_call","tool_name":"mail.send","tool_params":{}},"requestedSchema":{"type":"object","properties":{}}}}
{"method":"turn/completed","params":{"threadId":"t","turn":{"id":"T","status":"completed"}}}`, r)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(w.sent)
	for _, want := range []string{
		`"_default":{"enabled":false}`, `"other":{"enabled":false}`, `"own":{"enabled":false}`,
		`"mail":{"approvals_reviewer":"user","default_tools_approval_mode":"writes","enabled":true,"links":{"l":{"approvals_reviewer":"user","default_tools_approval_mode":"writes"}},"tools":{"send":{"approval_mode":"writes","approvals_reviewer":"user"}}}`,
		`"action":"accept"`,
	} {
		if !strings.Contains(string(data), want) {
			t.Errorf("missing %s in %s", want, data)
		}
	}
	for _, reply := range []string{`{"id":4,"result":{"apps":[{"id":"other","enabled":true}]}}`, `{"id":4,"error":{"code":-32601}}`} {
		w, err := run(head+reply, r)
		if err == nil || errors.Is(err, io.EOF) || strings.Contains(string(mustJSON(w.sent)), "turn/start") {
			t.Fatal(reply, err)
		}
	}
}

func mustJSON(v any) []byte { data, _ := json.Marshal(v); return data }

func TestReadOnlyRunsGetNoConnectors(t *testing.T) {
	for _, change := range []func(*agent.Request){func(r *agent.Request) { r.Plan = true }, func(r *agent.Request) { r.ReadOnly = true }} {
		f := script("")
		r := request()
		r.Connectors = []agent.Connector{{ID: driveURL}}
		change(&r)
		_, _ = f.run(t, "claude", r, agent.Hooks{})
		if !slices.Contains(f.launch.Args, "--strict-mcp-config") {
			t.Fatal(f.launch.Args)
		}
	}
}

func TestPreparedCLIKeepsItsConnectors(t *testing.T) {
	r := request()
	plain := (adapter{}).idleKey(r)
	r.Connectors = []agent.Connector{{ID: driveURL}}
	if (adapter{}).idleKey(r) == plain {
		t.Fatal("a changed choice reuses the prepared CLI")
	}
}

func TestReadConnectors(t *testing.T) {
	read := func(t *testing.T, name, input string, env ...string) (*replay, []agent.Connector, error) {
		f := script(input)
		conn, err := New(f, env).Resolve(name, "")
		if err != nil {
			t.Fatal(err)
		}
		out, err := conn.ReadConnectors(t.Context())
		return f, out, err
	}
	synctest.Test(t, func(t *testing.T) {
		wild := proxied("Wild", "connected", "https://*.example")
		f, got, err := read(t, "claude", claudeInit+claudeStatus()+claudeStatus(proxied("Mail", "pending", "https://m.example"))+
			claudeStatus(proxied("Mail", "needs-auth", "https://m.example"), proxied("Drive", "connected", driveURL), wild, hiveServer), "HOME=/h")
		if err != nil || !slices.Equal(got, []agent.Connector{{ID: driveURL, Name: "Drive"}, {ID: "https://m.example", Name: "Mail", NeedsAuth: true}}) {
			t.Fatal(got, err)
		}
		if i := slices.Index(f.launch.Args, "--settings"); f.launch.Args[i+1] != `{"allowedMcpServers":[{"serverUrl":"https://*"}],"permissions":{"ask":["mcp__claude_ai_*"]}}` || !slices.Contains(f.launch.Args, "--setting-sources") {
			t.Fatal(f.launch.Args)
		}
		if _, got, err := read(t, "claude", claudeInit+strings.Repeat(claudeStatus(), 60), "HOME=/h"); err != nil || len(got) != 0 {
			t.Fatal(got, err)
		}
	})
	_, got, err := read(t, "codex", `{"id":1,"result":{}}{"id":2,"result":{"apps":[{"id":"b","runtimeName":"Slack","enabled":true},{"id":"a","enabled":false}]}}`, "HOME=/h")
	if err != nil || !slices.Equal(got, []agent.Connector{{ID: "a", Name: "a"}, {ID: "b", Name: "Slack"}}) {
		t.Fatal(got, err)
	}
	for _, bad := range [][2]string{
		{"claude", ""}, {"claude", claudeInit}, {"claude", claudeInit + `{"type":"control_response","response":{"request_id":"mcp-status","subtype":"success","response":{}}}`},
		{"codex", ""}, {"codex", `{"id":1,"result":{}}`}, {"codex", `{"id":1,"result":{}}{"id":2,"result":{"apps":[{"id":""}]}}`},
	} {
		if _, _, err := read(t, bad[0], bad[1], "HOME=/h"); err == nil {
			t.Error(bad)
		}
	}
	if _, _, err := read(t, "codex", ""); err == nil {
		t.Error("no HOME")
	}
	if conn, _ := New(nil, nil).Resolve("pi", ""); conn.ReadConnectors != nil {
		t.Error("pi has no connectors")
	}
}
