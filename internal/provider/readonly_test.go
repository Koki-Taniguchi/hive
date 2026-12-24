package provider

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

func readOnly() agent.Request {
	r := request()
	r.ReadOnly = true
	return r
}

func TestRefuseReadOnlyRunWithAccessBeforeLaunch(t *testing.T) {
	// A permission the provider accepts, so that only the read-only rule refuses it.
	for name, mode := range map[string]policy.Permission{"codex": policy.Auto, "claude": policy.AcceptEdits, "agy": policy.Bypass, "pi": policy.Bypass} {
		for field, set := range map[string]func(*agent.Request){
			"permission": func(r *agent.Request) { r.Permission = mode },
			"grant":      func(r *agent.Request) { r.Grant = agent.Grant{Run: "request", Secret: "s"} },
			"delegate":   func(r *agent.Request) { r.Delegate = new(agent.Delegate) },
			"upstreams":  func(r *agent.Request) { r.Upstreams = new(agent.Upstreams) },
			"servers":    func(r *agent.Request) { r.Servers = new(agent.ToolSet) },
		} {
			r, f := readOnly(), script("")
			set(&r)
			if _, err := f.run(t, name, r, agent.Hooks{}); err == nil || !strings.Contains(err.Error(), "a read-only run takes no") || f.calls != 0 {
				t.Fatal(name, field, err, f.calls)
			}
		}
		for field, set := range map[string]func(*agent.Request){
			"plan":    func(r *agent.Request) { r.Plan = true },
			"session": func(r *agent.Request) { r.ResumeID = "saved" },
		} {
			r, f := readOnly(), script("")
			set(&r)
			if _, err := f.run(t, name, r, agent.Hooks{}); err == nil || f.calls != 0 {
				t.Fatal(name, field, err, f.calls)
			}
		}
	}
}

func TestClaudeReadOnlyRun(t *testing.T) {
	f := script(`{"type":"control_response","response":{"subtype":"success","request_id":"init"}}
 {"type":"system","subtype":"init","permissionMode":"default"}
 {"type":"control_request","request_id":"x","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"ls"}}}
 {"type":"control_request","request_id":"q","request":{"subtype":"can_use_tool","tool_name":"AskUserQuestion","input":{"questions":` + claudeQuestions + `}}}
 {"type":"result","subtype":"success","result":"answer","session_id":"native"}`)
	out, err := f.run(t, "claude", readOnly(), neverApprove(t))
	if err != nil || out.Text != "answer" || out.Session != "" {
		t.Fatal(out, err)
	}
	if !slices.Equal(f.launch.Args, []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--include-partial-messages", "--verbose", "--permission-prompt-tool", "stdio", "--permission-mode", "default", "--thinking-display", "summarized", "--strict-mcp-config", "--disable-slash-commands", "--tools", "Read,Grep,Glob", "--setting-sources", "", "--settings", `{"disableAllHooks":true}`, "--no-session-persistence"}) {
		t.Fatal(f.launch.Args)
	}
	checkWire(t, f.sent[2:], `
 {"type":"control_response","response":{"request_id":"x","subtype":"success","response":{"behavior":"deny","message":"not approved by user"}}}
 {"type":"control_response","response":{"request_id":"q","subtype":"success","response":{"behavior":"deny","message":"user did not answer"}}}`)
}

const readOnlyIntro = `{"id":1,"result":{}}
 {"id":2,"result":{"config":{"features":{"hooks":false,"plugins":false,"apps":false,"skill_mcp_dependency_install":false},"mcp_servers":{"abc":{"url":"private"},"hive":{"command":"never"}}}}}
 {"id":3,"result":{"model":"actual","approvalPolicy":"on-request","approvalsReviewer":"user","sandbox":{"type":"readOnly","networkAccess":false},"thread":{"id":"n","ephemeral":true,"experimentalRawEvents":true,"path":null}}}`

func TestCodexReadOnlyRun(t *testing.T) {
	f := script(readOnlyIntro + `
 {"id":4,"result":{"turn":{"id":"t"}}}
 {"id":11,"method":"item/commandExecution/requestApproval","params":{"threadId":"n","turnId":"t","command":"x"}}
 {"method":"item/started","params":{"threadId":"n","turnId":"t","item":{"type":"fileChange","id":"f","status":"inProgress","changes":[{"path":"/workspace/a.go","kind":{"type":"add"},"diff":"package a\n"}]}}}
 {"id":12,"method":"item/fileChange/requestApproval","params":{"threadId":"n","turnId":"t","itemId":"f"}}
 {"id":13,"method":"item/permissions/requestApproval","params":{"threadId":"n","turnId":"t"}}
 {"id":14,"method":"item/tool/requestUserInput","params":{"threadId":"n","turnId":"t","itemId":"q","isBlocking":true,"questions":[{"id":"k","header":"Kind","question":"What?"}]}}
 {"method":"item/completed","params":{"threadId":"n","turnId":"t","item":{"type":"agentMessage","id":"a","text":"answer"}}}` + planEnd)
	out, err := f.run(t, "codex", readOnly(), neverApprove(t))
	if err != nil || out.Text != "answer" || out.Session != "" {
		t.Fatal(out, err)
	}
	if !slices.Equal(f.launch.Args, readOnlyCodexArgs()) {
		t.Fatal(f.launch.Args)
	}
	// The complete list also shows that collaborationMode/list is never called.
	checkWire(t, f.sent, `
 {"id":1,"method":"initialize","params":{"clientInfo":{"name":"hive","version":"0.1.0"},"capabilities":{"experimentalApi":true}}}
 {"method":"initialized","params":{}}
 {"id":2,"method":"config/read","params":{"cwd":"/workspace","includeLayers":false}}
 {"id":3,"method":"thread/start","params":{"config":{"mcp_servers":{"abc":{"enabled":false},"hive":{"enabled":false}}},"cwd":"/workspace","ephemeral":true,"experimentalRawEvents":true,"approvalPolicy":"on-request","approvalsReviewer":"user","sandbox":"read-only"}}
 {"id":4,"method":"turn/start","params":{"threadId":"n","input":[{"type":"text","text":"offline probe"}],"summary":"auto"}}
 {"id":11,"result":{"decision":"decline"}}
 {"id":12,"result":{"decision":"decline"}}
 {"id":13,"result":{"permissions":{},"scope":"turn"}}
 {"id":14,"result":{"answers":{}}}`)
}

func TestCodexReadOnlyRunRefusesWiderAccess(t *testing.T) {
	r := readOnly()
	r.Context = "sensitive"
	for _, pair := range [][2]string{
		{`"id":2,`, `"id":2,"error":{"code":-1},`}, {`"mcp_servers"`, `"bogus"`}, {`"hooks":false`, `"hooks":true`}, {`"apps":false`, `"apps":null`},
		{`"readOnly"`, `"workspaceWrite"`}, {`"networkAccess":false`, `"networkAccess":true`}, {`"ephemeral":true,"experimentalRawEvents":true`, `"ephemeral":false`},
	} {
		f := script(strings.Replace(readOnlyIntro, pair[0], pair[1], 1))
		if _, err := f.run(t, "codex", r, agent.Hooks{}); err == nil || errors.Is(err, io.EOF) {
			t.Fatal(pair, err)
		}
		for _, p := range f.sent {
			if p["method"] == "thread/inject_items" || p["method"] == "turn/start" {
				t.Fatal(pair, p)
			}
		}
	}
}

// misplaced ignores the request for an empty directory.
type misplaced struct{ *replay }

func (m misplaced) Exchange(_ context.Context, _ Launch, fn func(Wire) error) error {
	return fn(struct{ Wire }{m.replay})
}

func TestReadOnlyWithoutProject(t *testing.T) {
	r := agent.Request{ReadOnly: true, Ephemeral: true, Instructions: "You draft goals.", Prompt: "draft a goal"}
	for name, raw := range map[string]string{
		"codex":  readOnlyIntro + `{"id":4,"result":{"turn":{"id":"t"}}}` + planEnd,
		"agy":    `{"id":1,"result":{"protocolVersion":1}}{"id":2,"result":{"sessionId":"s"}}{"id":3,"result":{"stopReason":"end_turn"}}`,
		"claude": `{"type":"control_response","response":{"request_id":"init","subtype":"success"}}{"type":"result","subtype":"success","result":"goal"}`,
		"pi":     `{"type":"response","id":"state","command":"get_state","success":true,"data":{"sessionId":"tmp","messageCount":0,"pendingMessageCount":0}}{"type":"response","id":"turn","success":true}{"type":"agent_settled"}`,
	} {
		t.Run(name, func(t *testing.T) {
			f := script(raw)
			conn, _ := New(misplaced{f}, nil).Resolve(name, "")
			if _, err := conn.Driver.Run(t.Context(), r, neverApprove(t)); err == nil || len(f.sent) != 0 {
				t.Fatal("started without an isolated workspace", err, f.sent)
			}
			if _, err := f.run(t, name, r, neverApprove(t)); err != nil || !f.launch.EmptyDir || f.launch.Dir != "" {
				t.Fatal(err, f.launch)
			}
			args := f.launch.Args
			switch name {
			case "codex":
				for _, msg := range f.sent[2:4] { // config/read and thread/start
					if msg["params"].(object)["cwd"] != "/empty" {
						t.Fatal(msg)
					}
				}
			case "agy":
				if !f.launch.TemporaryAgy || f.sent[1]["params"].(object)["cwd"] != "/empty" {
					t.Fatal(f.launch, f.sent)
				}
			case "claude":
				if i := slices.Index(args, "--tools"); i < 0 || args[i+1] != "" || !slices.Contains(args, "--strict-mcp-config") {
					t.Fatal(args)
				}
				// The instructions replace the coding agent's role and are not repeated.
				if i := slices.Index(args, "--system-prompt"); i < 0 || args[i+1] != r.Instructions {
					t.Fatal(args)
				}
				if got := f.sent[1]["message"].(object)["content"]; got != r.Prompt {
					t.Fatal(got)
				}
			case "pi":
				if !slices.Contains(args, "--no-tools") || !slices.Contains(args, "--no-mcp") {
					t.Fatal(args)
				}
			}
		})
	}
}

func TestOtherReadOnlyRunsDeclineEveryTool(t *testing.T) {
	f := script(`{"id":1,"result":{"protocolVersion":1}}{"id":2,"result":{"sessionId":"s"}}
 {"id":0,"method":"session/request_permission","params":{"sessionId":"s","toolCall":{"title":"run","rawInput":{"cmd":"a"}},"options":[{"kind":"allow_once","optionId":"yes"},{"kind":"reject_once","optionId":"no"}]}}
 {"id":3,"result":{"stopReason":"end_turn"}}{"id":4,"result":{"stopReason":"end_turn"}}`)
	if _, err := f.run(t, "agy", readOnly(), neverApprove(t)); err != nil {
		t.Fatal(err)
	}
	// Writes in its own workspace need no approval, so it must not get the user's.
	if p := f.sent[1]["params"].(object); !f.launch.EmptyDir || p["cwd"] != "/empty" {
		t.Fatal(f.launch, p)
	}
	checkWire(t, f.sent[3:], `{"jsonrpc":"2.0","id":0,"result":{"outcome":{"outcome":"selected","optionId":"no"}}}{"jsonrpc":"2.0","id":4,"method":"session/prompt","params":{"sessionId":"s","prompt":[{"type":"text","text":"`+agyGoOn+`"}]}}`)
	conn, err := New(misplaced{f}, nil).Resolve("agy", "")
	if err != nil {
		t.Fatal(err)
	}
	sent := len(f.sent)
	if _, err := conn.Driver.Run(t.Context(), readOnly(), agent.Hooks{}); err == nil || len(f.sent) != sent {
		t.Fatal("ran agy in the workspace", err)
	}
	f = script("")
	if _, err := f.run(t, "pi", readOnly(), neverApprove(t)); !errors.Is(err, io.EOF) || f.launch.EmptyDir || f.launch.Dir != "/workspace" || !slices.Contains(f.launch.Args, "--no-tools") || !slices.Contains(f.launch.Args, "--no-session") {
		t.Fatal(err, f.launch.Args)
	}
}
