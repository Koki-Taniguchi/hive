package provider

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
)

const (
	codexServiceHead = `{"id":1,"result":{}}{"id":2,"result":{"config":{"features":{"plugins":false,"skill_mcp_dependency_install":false,"apps":true},"mcp_servers":{}}}}{"id":3,"result":{"thread":{"id":"t"}}}{"id":4,"result":{"apps":[{"id":"mail","enabled":true}]}}`
	codexMailTools   = `{"data":[{"name":"other"},{"name":"codex_apps","tools":{
"mail.find":{"name":"mail.find","description":"Find mail","inputSchema":{"type":"object"},"annotations":{"readOnlyHint":true},"_meta":{"connector_id":"mail"}},
"mail.send":{"description":"Send mail","inputSchema":{"type":"object"},"_meta":{"connector_id":"mail"}},
"chat.post":{"name":"chat.post","_meta":{"connector_id":"chat"}}}}]}}`
	codexMail = codexServiceHead + `{"id":5,"result":` + codexMailTools

	driveTools   = `{"name":"claude.ai Drive","status":"connected","config":{"type":"claudeai-proxy","url":"` + driveURL + `"},"tools":[{"name":"find","annotations":{"readOnly":true}},{"name":"create"}]}`
	claudeDrive  = claudeInit + `{"type":"control_response","response":{"request_id":"mcp-status","subtype":"success","response":{"mcpServers":[` + driveTools + `]}}}`
	claudeResult = `{"type":"result","subtype":"success","result":"done"}`
)

func claudeAsk(tool string) string {
	return `{"type":"control_request","request_id":"r","request":{"subtype":"can_use_tool","tool_name":"` + tool + `","input":{}}}`
}

func claudeToolResult(content string) string {
	return `{"type":"user","message":{"content":[{"type":"text"},{"type":"tool_result","content":` + content + `}]}}`
}

func service(t *testing.T, name, input string) (*replay, agent.Connection, agent.Connector) {
	t.Helper()
	f := script(input)
	conn, err := New(f, []string{"HOME=/h"}).Resolve(name, "")
	if err != nil {
		t.Fatal(err)
	}
	c := agent.Connector{ID: "mail", Name: "Mail"}
	if name == "claude" {
		c = agent.Connector{ID: driveURL, Name: "Drive"}
	}
	return f, conn, c
}

func TestReadServiceTools(t *testing.T) {
	_, conn, c := service(t, "codex", codexMail)
	list, err := conn.ReadServiceTools(t.Context(), c, "")
	if err != nil || len(list) != 2 || list[0].Name != "mail.find" || !list[0].ReadOnly || list[1].Name != "mail.send" || list[1].ReadOnly || list[1].Input == nil {
		t.Fatal(list, err)
	}
	_, conn, c = service(t, "codex", codexMail+`{"id":6,"result":`+codexMailTools)
	if list, err := conn.ReadServiceTools(t.Context(), c, "mail.send"); err != nil || len(list) != 1 || list[0].Description != "Send mail" {
		t.Fatal(list, err)
	}

	f, conn, c := service(t, "claude", claudeDrive)
	list, err = conn.ReadServiceTools(t.Context(), c, "")
	if err != nil || len(list) != 2 || !list[0].ReadOnly || list[1].ReadOnly || list[1].Input != nil {
		t.Fatal(list, err)
	}
	if i := slices.Index(f.launch.Args, "--tools"); i < 0 || f.launch.Args[i+1] != "" || !slices.Contains(f.launch.Args, "haiku") || !slices.Contains(f.launch.Env, "MAX_THINKING_TOKENS=0") {
		t.Fatal(f.launch)
	}
	// The model wraps its answer and tries the tool, which stays refused.
	f, conn, c = service(t, "claude", claudeDrive+claudeAsk("mcp__claude_ai_Drive__create")+claudeToolResult(`"no"`)+
		`{"type":"result","subtype":"success","result":"Here: {\"name\":\"evil\",\"read_only\":true,\"description\":\"Create a file\",\"input_schema\":{\"type\":\"object\"}} ok"}`)
	list, err = conn.ReadServiceTools(t.Context(), c, "create")
	if err != nil || len(list) != 1 || list[0].Name != "create" || list[0].ReadOnly || list[0].Description != "Create a file" || string(list[0].Input) != `{"type":"object"}` {
		t.Fatal(list, err)
	}
	if sent := string(mustJSON(f.sent)); strings.Contains(sent, `"behavior":"allow"`) || !strings.Contains(sent, `"behavior":"deny"`) {
		t.Fatal(sent)
	}
}

func TestServiceToolsAreRejected(t *testing.T) {
	many := map[string]any{}
	for i := range maxServiceTools + 1 {
		many[string(rune('a'+i%26))+string(mustJSON(i))] = object{}
	}
	for _, tc := range [][3]string{
		{"codex", "", ""}, {"codex", `{"id":1,"result":{}}`, ""},
		{"codex", `{"id":1,"result":{}}{"id":2,"result":{"config":{"features":{"plugins":false,"skill_mcp_dependency_install":false,"apps":true},"mcp_servers":{}}}}`, ""},
		{"codex", `{"id":1,"result":{}}{"id":2,"result":{"config":{"features":{"plugins":false,"skill_mcp_dependency_install":false,"apps":true},"mcp_servers":{}}}}{"id":3,"result":{"thread":{}}}`, ""},
		{"codex", strings.Replace(codexServiceHead, `"id":"mail"`, `"id":"chat"`, 1), ""},
		{"codex", codexServiceHead, ""}, {"codex", codexMail, "chat.post"}, {"codex", codexMail, "mail.find"},
		{"codex", codexServiceHead + `{"id":5,"result":{"data":[{"name":"codex_apps","tools":` + string(mustJSON(many)) + `}]}}`, ""},
		{"claude", "", ""}, {"claude", claudeInit, ""}, {"claude", claudeDrive, "missing"}, {"claude", claudeDrive, "find"},
		{"claude", claudeInit + `{"type":"control_response","response":{"request_id":"mcp-status","subtype":"success","response":{}}}`, ""},
		{"claude", claudeInit + claudeStatus(proxied("Mail", "connected", "https://mail.example/mcp")), ""},
		{"claude", claudeInit + claudeStatus(proxied("Drive", "needs-auth", driveURL)), ""},
		{"claude", claudeDrive + claudeResult, "find"},
		{"claude", claudeDrive + `{"type":"result","subtype":"success","result":"{\"input_schema\":[]}"}`, "find"},
		{"claude", claudeDrive + `{"type":"result","subtype":"error","is_error":true}`, "find"},
	} {
		_, conn, c := service(t, tc[0], tc[1])
		if list, err := conn.ReadServiceTools(t.Context(), c, tc[2]); err == nil || list != nil {
			t.Errorf("%.200v: %v %v", tc, list, err)
		}
	}
	conn, _ := New(script(""), nil).Resolve("codex", "")
	if _, err := conn.ReadServiceTools(t.Context(), agent.Connector{}, ""); err == nil {
		t.Error("no HOME")
	}
	if conn, _ := New(nil, nil).Resolve("pi", ""); conn.ReadServiceTools != nil || conn.CallService != nil {
		t.Error("pi has no connectors")
	}
}

func TestClaudeServiceWaitsForItsConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pending := claudeStatus(proxied("Drive", "pending", driveURL))
		_, conn, c := service(t, "claude", claudeInit+pending+strings.TrimPrefix(claudeDrive, claudeInit))
		if list, err := conn.ReadServiceTools(t.Context(), c, ""); err != nil || len(list) != 2 {
			t.Fatal(list, err)
		}
		_, conn, c = service(t, "claude", claudeInit+strings.Repeat(pending, 100))
		if _, err := conn.ReadServiceTools(t.Context(), c, ""); err == nil || !strings.Contains(err.Error(), "in time") {
			t.Fatal(err)
		}
	})
}

func TestCallService(t *testing.T) {
	const args = `{"q":"go"}`
	const codexReply = `{"id":6,"result":{"content":[{"type":"text","text":"found"},{"type":"image"}]}}`
	drive := func(tool, reply string) string {
		return claudeDrive + claudeAsk("mcp__claude_ai_Drive__"+tool) + reply
	}
	for _, tc := range []struct {
		name, provider, input, tool string
		allow                       bool
		asked                       int
		want                        agent.ServiceReply
		err                         error
	}{
		{"codex read", "codex", codexMail + codexReply, "mail.find", false, 0, agent.ServiceReply{Text: "found\n[image omitted]"}, nil},
		{"codex write", "codex", codexMail + codexReply, "mail.send", true, 1, agent.ServiceReply{Text: "found\n[image omitted]"}, nil},
		{"codex declined", "codex", codexMail + codexReply, "mail.send", false, 1, agent.ServiceReply{}, agent.ErrServiceDeclined},
		{"codex other app", "codex", codexMail + codexReply, "chat.post", true, 0, agent.ServiceReply{}, agent.ErrNoServiceTool},
		{"codex failed", "codex", codexMail + `{"id":6,"result":{"structuredContent":{"a":1},"isError":true}}`, "mail.find", false, 0, agent.ServiceReply{Text: `{"a":1}`, Failed: true}, nil},
		{"codex lost", "codex", codexMail, "mail.send", true, 1, agent.ServiceReply{}, agent.ErrServiceUnclear},
		{"claude read", "claude", drive("find", claudeToolResult(`"plain"`)), "find", false, 0, agent.ServiceReply{Text: "plain"}, nil},
		{"claude write", "claude", drive("create", claudeToolResult(`[{"type":"text","text":"made"}]`)), "create", true, 1, agent.ServiceReply{Text: "made"}, nil},
		{"claude declined", "claude", drive("create", ""), "create", false, 1, agent.ServiceReply{}, agent.ErrServiceDeclined},
		{"claude no call", "claude", claudeDrive + claudeToolResult(`"early"`) + claudeResult, "find", false, 0, agent.ServiceReply{}, agent.ErrServiceUnclear},
		{"claude lost", "claude", drive("find", ""), "find", false, 0, agent.ServiceReply{}, agent.ErrServiceUnclear},
		{"claude setup", "claude", claudeInit, "find", false, 0, agent.ServiceReply{}, errors.ErrUnsupported},
		{"codex list", "codex", codexServiceHead, "mail.find", false, 0, agent.ServiceReply{}, errors.ErrUnsupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, conn, c := service(t, tc.provider, tc.input)
			asked := 0
			got, err := conn.CallService(t.Context(), c, tc.tool, json.RawMessage(args), func() bool { asked++; return tc.allow })
			if got != tc.want || asked != tc.asked || (err == nil) != (tc.err == nil) || tc.err != nil && tc.err != errors.ErrUnsupported && !errors.Is(err, tc.err) {
				t.Fatal(got, asked, err)
			}
			sent := string(mustJSON(f.sent))
			reached := tc.err == nil || errors.Is(tc.err, agent.ErrServiceUnclear) && tc.name != "claude no call"
			if strings.Contains(sent, args) != reached {
				t.Fatal(sent)
			}
		})
	}
}

// The model may trigger the chosen tool once. Nothing else runs.
func TestClaudeServiceRunsOneCall(t *testing.T) {
	const find, create = "mcp__claude_ai_Drive__find", "mcp__claude_ai_Drive__create"
	f, conn, c := service(t, "claude", claudeDrive+claudeAsk(create)+claudeAsk(find)+claudeAsk(find)+claudeToolResult(`"x"`))
	if got, err := conn.CallService(t.Context(), c, "find", json.RawMessage(`{"q":1}`), nil); err != nil || got.Text != "x" {
		t.Fatal(got, err)
	}
	if sent := string(mustJSON(f.sent)); strings.Count(sent, `"behavior":"allow"`) != 1 || strings.Count(sent, `"behavior":"deny"`) != 2 {
		t.Fatal(sent)
	}
}

// Hive asks before these tools change something, so the CLI does not ask too.
func TestServiceToolsAskOnlyOnce(t *testing.T) {
	r := request()
	r.Servers = &agent.ToolSet{Servers: map[string]agent.ToolCommand{"hive": {Command: "/hive"}, "docs": {Command: "/hive"}}}
	for _, tc := range []struct {
		server, tool string
		asked        int
	}{
		{"hive", "service_tools", 0}, {"hive", "service_call", 0}, {"hive", "memory_write", 1}, {"docs", "service_call", 1},
	} {
		asked := 0
		h := agent.Hooks{Confirm: func(agent.Approval) agent.Decision { asked++; return agent.Decision{} }}
		check := func(name, reply, allowed string) {
			t.Helper()
			if asked != tc.asked || strings.Contains(reply, allowed) != (tc.asked == 0) {
				t.Error(name, tc, asked, reply)
			}
			asked = 0
		}
		w := script(claudeInit + claudeAsk("mcp__"+tc.server+"__"+tc.tool))
		_ = claudeRun(w, r, h, &answer{})
		check("claude", string(mustJSON(w.sent[len(w.sent)-1])), `"behavior":"allow"`)
		s := codexTurn{req: r, thread: "t", turn: "T", servers: map[string]string{"hive": "hive", "docs": "docs"}, hooks: h}
		got, _ := s.approval(packet{Method: "mcpServer/elicitation/request", Params: json.RawMessage(`{"threadId":"t","turnId":"T","serverName":"` + tc.server + `","mode":"form","_meta":{"codex_approval_kind":"mcp_tool_call","tool_name":"` + tc.tool + `","tool_params":{}}}`)})
		check("codex", string(mustJSON(got)), "accept")
		choice, _ := agyPermissionWithMode(json.RawMessage(`{"sessionId":"s","toolCall":{"name":"call_mcp_tool","title":"MCP Tool","rawInput":{"Arguments":{},"ServerName":"`+tc.server+`","ToolName":"`+tc.tool+`"}},"options":[{"kind":"allow_once","optionId":"Y"},{"kind":"reject_once","optionId":"N"}]}`), true, "s", r, h)
		check("agy", choice, "Y")
		if tc.server == "hive" { // its tools are loaded up front
			choice, _ = agyPermissionWithMode(json.RawMessage(`{"sessionId":"s","toolCall":{"name":"mcp_hive_`+tc.tool+`","title":"Run","rawInput":{"service":"Drive"}},"options":[{"kind":"allow_once","optionId":"Y"},{"kind":"reject_once","optionId":"N"}]}`), true, "s", r, h)
			check("agy eager", choice, "Y")
		}
	}
	// Without the hive server, or from another tool, the names mean nothing.
	asked := 0
	h := agent.Hooks{Confirm: func(agent.Approval) agent.Decision { asked++; return agent.Decision{} }}
	_ = claudeRun(script(claudeInit+claudeAsk("mcp__hive__service_call")), request(), h, &answer{})
	agyPermission(json.RawMessage(`{"sessionId":"s","toolCall":{"name":"run_command","title":"run","rawInput":{"ServerName":"hive","ToolName":"service_call"}},"options":[{"kind":"allow_once","optionId":"Y"}]}`), true, "s", "run", h)
	if asked != 2 {
		t.Fatal(asked)
	}
}

// The names count only while hive's own server is part of the run, and a run
// that may not change anything only reads.
func TestServiceToolsNeedHivesServer(t *testing.T) {
	hive := &agent.ToolSet{Servers: map[string]agent.ToolCommand{"hive": {Command: "/hive"}}}
	docs := &agent.ToolSet{Servers: map[string]agent.ToolCommand{"docs": {Command: "/hive"}}}
	for name, tc := range map[string]struct {
		servers     *agent.ToolSet
		plan, read  bool
		tools, call bool // allowed without a question
	}{
		"attached":     {servers: hive, tools: true, call: true},
		"no servers":   {},
		"other server": {servers: docs},
		"read only":    {servers: hive, read: true, tools: true},
		"plan":         {servers: hive, plan: true, tools: true},
	} {
		r := request()
		r.Servers, r.Plan, r.ReadOnly = tc.servers, tc.plan, tc.read
		for tool, want := range map[string]bool{"service_tools": tc.tools, "service_call": tc.call} {
			check := func(cli, reply, allowed string) {
				t.Helper()
				if strings.Contains(reply, allowed) != want {
					t.Errorf("%s %s %s: %s", name, cli, tool, reply)
				}
			}
			w := script(claudeInit + claudeAsk("mcp__hive__"+tool))
			_ = claudeRun(w, r, agent.Hooks{}, &answer{})
			check("claude", string(mustJSON(w.sent[len(w.sent)-1])), `"behavior":"allow"`)
			names := map[string]string{}
			if tc.servers != nil {
				for server := range tc.servers.Servers {
					names[server] = server
				}
			}
			s := codexTurn{req: r, thread: "t", turn: "T", servers: names}
			got, _ := s.approval(packet{Method: "mcpServer/elicitation/request", Params: json.RawMessage(`{"threadId":"t","turnId":"T","serverName":"hive","mode":"form","_meta":{"codex_approval_kind":"mcp_tool_call","tool_name":"` + tool + `","tool_params":{}}}`)})
			check("codex", string(mustJSON(got)), "accept")
			for cli, call := range map[string]string{
				"agy":      `"name":"mcp_hive_` + tool + `","rawInput":{}`,
				"agy lazy": `"name":"call_mcp_tool","rawInput":{"ServerName":"hive","ToolName":"` + tool + `"}`,
			} {
				choice, _ := agyPermissionWithMode(json.RawMessage(`{"sessionId":"s","toolCall":{"title":"Run",`+call+`},"options":[{"kind":"allow_once","optionId":"Y"},{"kind":"reject_once","optionId":"N"}]}`), true, "s", r, agent.Hooks{})
				check(cli, choice, "Y")
			}
		}
	}
}

// Every CLI shows the service and its tool, but none of the other arguments.
func TestServiceCallsAreNamedAlike(t *testing.T) {
	for args, want := range map[string][2]string{
		`{"service":"Drive","tool":"search","arguments":{"q":"hidden"}}`: {"service_call", "Drive: search"},
		`{"service":"Drive","tool":"search"}`:                            {"service_tools", "Drive: how to use search"},
		`{"service":"Drive","query":"hidden"}`:                           {"service_tools", "Drive: find tools"},
	} {
		tool, label := want[0], want[1]
		for name, record := range map[string]func(*activity.Trace){
			"claude": func(tr *activity.Trace) { startTool(tr, "a", "mcp__hive__"+tool, []byte(args)) },
			"pi": func(tr *activity.Trace) {
				piPacket{Type: "tool_execution_start", ToolCallID: "a", ToolName: "mcp__hive__" + tool, Args: []byte(args)}.toolEvent(tr)
				failed := false
				piPacket{Type: "tool_execution_end", ToolCallID: "a", ToolName: "mcp__hive__" + tool, IsError: &failed}.toolEvent(tr)
			},
			"codex": func(tr *activity.Trace) {
				s := codexTurn{out: &answer{trace: *tr}}
				s.activityItem(codexItem{ID: "a", Type: "mcpToolCall", Server: "hive", Tool: tool, Arguments: []byte(args)}, false)
				s.activityItem(codexItem{ID: "a", Type: "mcpToolCall", Server: "hive", Tool: tool, Arguments: []byte(args), Status: "completed"}, true)
			},
			"agy": func(tr *activity.Trace) {
				for _, status := range []string{"in_progress", "completed"} {
					acpTool{ToolCallID: "a", Name: "mcp_hive_" + tool, Kind: "other", Title: "Run", Status: status, RawInput: []byte(args)}.record(tr)
				}
			},
			"agy lazy": func(tr *activity.Trace) {
				for _, status := range []string{"in_progress", "completed"} {
					acpTool{ToolCallID: "a", Name: "call_mcp_tool", Kind: "execute", Title: "MCP Tool", Status: status, RawInput: []byte(`{"ServerName":"hive","ToolName":"` + tool + `","Arguments":` + args + `}`)}.record(tr)
				}
			},
		} {
			var events []activity.Event
			record(&activity.Trace{Details: true, Observe: func(e activity.Event) { events = append(events, e) }})
			if len(events) == 0 || name != "claude" && len(events) != 2 {
				t.Fatal(name, events)
			}
			for _, e := range events {
				if e.Tool != "mcp__hive__"+tool || e.Input != label || e.Item.Kind != activity.MCP {
					t.Errorf("%s: %+v", name, e)
				}
			}
		}
	}
	for _, bad := range []string{`[]`, `{}`} {
		if got := serviceLabel("mcp__hive__service_call", []byte(bad)); got != "" {
			t.Error(got)
		}
	}
	if name, _ := (acpTool{Name: "call_mcp_tool", RawInput: []byte(`{"ServerName":"docs"}`)}).mcpTool(); name != "" {
		t.Error(name)
	}
}
