package provider

import (
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/meter"
)

func temporaryCodexArgs() []string {
	return []string{"app-server", "--stdio", "-c", "features.memories=false", "-c", "memories.generate_memories=false", "-c", "memories.use_memories=false", "-c", `history.persistence="none"`, "-c", "features.plugins=false", "-c", "features.apps=false", "-c", "features.skill_mcp_dependency_install=false", "-c", "skills.include_instructions=false", "-c", "skills.bundled.enabled=false"}
}

func readOnlyCodexArgs() []string {
	return slices.Insert(temporaryCodexArgs(), 16, "-c", "features.hooks=false")
}
func TestTemporaryByDefault(t *testing.T) {
	for _, tc := range []struct{ name, raw, reply string }{
		{"codex", `
			{"id":1,"result":{"userAgent":"test"}}
			{"id":2,"result":{"model":"known","approvalPolicy":"on-request","approvalsReviewer":"user","sandbox":{"type":"readOnly","networkAccess":false},"thread":{"id":"native","ephemeral":true,"path":null}}}
			{"id":3,"result":{}}
			{"id":4,"result":{"turn":{"id":"T"}}}
			{"method":"thread/tokenUsage/updated","params":{"threadId":"native","turnId":"T","tokenUsage":{"total":{"inputTokens":11,"outputTokens":7,"totalTokens":18,"cachedInputTokens":5,"cacheWriteInputTokens":3,"reasoningOutputTokens":2},"last":{"totalTokens":11}}}}
			{"method":"turn/completed","params":{"threadId":"native","turn":{"id":"T","status":"completed"}}}
			`, ""},
		{"claude", `
			{"type":"control_response","response":{"request_id":"init","subtype":"success"}}
			{"type":"assistant","message":{"model":"known","content":[]}}
			{"type":"result","subtype":"success","session_id":"native","result":"answer","usage":{"input_tokens":3,"output_tokens":7,"cache_read_input_tokens":5,"cache_creation_input_tokens":3}}
			`, "answer"},
		{"pi", `
			{"type":"response","id":"state","command":"get_state","success":true,"data":{"sessionId":"tmp","messageCount":0,"pendingMessageCount":0,"model":{"id":"known"}}}
			{"type":"response","id":"turn","success":true}
			{"type":"message_end","message":{"role":"assistant","usage":{"input":1,"output":4,"cacheRead":2,"cacheWrite":1,"totalTokens":8}}}
			{"type":"message_end","message":{"role":"assistant","usage":{"input":2,"output":3,"cacheRead":3,"cacheWrite":2,"totalTokens":10}}}
			{"type":"agent_settled"}
			`, ""},
		{"agy", `
			{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}
			{"jsonrpc":"2.0","id":2,"result":{"sessionId":"native"}}
			{"jsonrpc":"2.0","id":3,"result":{"stopReason":"end_turn","usage":{"inputTokens":11,"outputTokens":7,"cachedReadTokens":5,"cachedWriteTokens":3,"totalTokens":18,"thoughtTokens":4}}}
			`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := script(tc.raw)
			conn, err := New(f, []string{"HOME=/fake", "PI_CODING_AGENT_SESSION_DIR=old"}).Resolve(tc.name, "")
			if err != nil || conn.Resumable {
				t.Fatal(conn, err)
			}
			r := request()
			r.ResumeID = "do-not-attach"
			if _, err = conn.Driver.Run(t.Context(), r, agent.Hooks{}); err == nil || f.calls != 0 {
				t.Fatal("resumed native session")
			}
			r.ResumeID = ""
			r.Context = "history from hive"
			r.Instructions = "fixed guide"
			v, err := conn.Driver.Run(t.Context(), r, agent.Hooks{})
			if err != nil || v.Session != "" || v.Text != tc.reply {
				t.Fatal(v, err)
			}
			u := v.Usage
			if u.Tokens == nil || *u.Tokens != 18 || u.Breakdown == nil || *u.Breakdown != (meter.Tokens{Input: 3, Output: 7, Read: 5, Write: 3}) || tc.name != "agy" && u.Model != "known" {
				t.Fatal(u)
			}
			if f.launch.TemporaryAgy != (tc.name == "agy") {
				t.Fatal(f.launch)
			}
			switch tc.name {
			case "claude":
				if !slices.Contains(f.launch.Args, "--no-session-persistence") || slices.Contains(f.launch.Args, "--resume") {
					t.Fatal(f.launch)
				}
			case "pi":
				if !slices.Contains(f.launch.Args, "--no-session") || slices.Contains(f.launch.Args, "--session") || slices.Contains(f.launch.Env, "PI_CODING_AGENT_SESSION_DIR=old") {
					t.Fatal(f.launch)
				}
			case "codex":
				if !slices.Equal(f.launch.Args, temporaryCodexArgs()) || f.sent[2]["params"].(object)["ephemeral"] != true || f.sent[3]["method"] != "thread/inject_items" {
					t.Fatal(f.sent)
				}
				// The fixed part comes first so that the prompt cache can keep it.
				item := f.sent[3]["params"].(object)["items"].([]any)[0].(object)
				content := item["content"].([]any)
				if len(content) != 2 || content[0].(object)["text"] != "fixed guide" || content[1].(object)["text"] != agent.ContextLabel+"history from hive" {
					t.Fatal(content)
				}
			case "agy":
				if f.sent[1]["method"] != "session/new" {
					t.Fatal(f.sent)
				}
			}
		})
	}
}

func TestPiRequiresConfirmedFreshStateBeforeHandoff(t *testing.T) {
	const first = `{"type":"response","id":"state","command":"get_state","success":true,"data":{"sessionId":"tmp","messageCount":0,"pendingMessageCount":0,"model":{"id":"known"}}}`
	for _, rewrite := range [][2]string{
		{`"get_state"`, `"turn"`},
		{`"get_state"`, `""`},
		{`"sessionId":"tmp"`, `"sessionId":" "`},
		{`"sessionId":"tmp"`, `"removed":true`},
		{`"sessionId":"tmp"`, `"sessionId":"tmp","sessionFile":"/existing"`},
		{`"sessionId":"tmp"`, `"sessionId":"tmp","isStreaming":true`},
		{`"messageCount":0`, `"messageCount":1`},
		{`"messageCount":0`, `"messageCount":-1`},
		{`"messageCount":0`, `"messageCount":null`},
		{`"pendingMessageCount":0`, `"pendingMessageCount":1`},
		{`"pendingMessageCount":0`, `"pendingMessageCount":-1`},
		{`"pendingMessageCount":0`, `"pendingMessageCount":null`},
		{first, `{"type":"response","id":"state","success":true}`},
	} {
		f := script(strings.Replace(first, rewrite[0], rewrite[1], 1))
		conn, _ := New(f, nil).Resolve("pi", "")
		r := request()
		r.Context = "private conversation"
		got, err := conn.Driver.Run(t.Context(), r, agent.Hooks{})
		if err == nil || !strings.Contains(err.Error(), "refusing to send") || got.Session != "" {
			t.Fatal(rewrite, got, err)
		}
		checkWire(t, f.sent, `{"id":"state","type":"get_state"}`)
	}
}

func TestRejectUnexpectedPersistenceBeforePrompt(t *testing.T) {
	for _, test := range []struct {
		name, reply string
		count       int
	}{
		{"codex", `{"id":1,"result":{"userAgent":"test"}} {"id":2,"result":{"approvalPolicy":"on-request","approvalsReviewer":"user","sandbox":{"type":"readOnly","networkAccess":false},"thread":{"id":"bad"}}}`, 3},
		{"codex", `{"id":1,"result":{"userAgent":"test"}} {"id":2,"result":{"approvalPolicy":"on-request","approvalsReviewer":"user","sandbox":{"type":"readOnly","networkAccess":false},"thread":{"id":"bad","ephemeral":true,"path":"/native"}}}`, 3},
		{"pi", `{"type":"response","id":"state","success":true,"data":{"sessionFile":"/file"}}`, 1},
	} {
		f := script(test.reply)
		conn, _ := New(f, nil).Resolve(test.name, "")
		r := request()
		r.Context = "private"
		got, err := conn.Driver.Run(t.Context(), r, agent.Hooks{})
		if err == nil || !strings.Contains(err.Error(), "refusing to send") || len(f.sent) != test.count || got.Session != "" {
			t.Fatal(f.sent, err)
		}
	}
	f := script(`{"id":1,"result":{"userAgent":"test"}} {"id":2,"result":{"approvalPolicy":"on-request","approvalsReviewer":"user","sandbox":{"type":"readOnly","networkAccess":false},"thread":{"id":"throwaway","ephemeral":true}}}`)
	conn, _ := New(f, nil).Resolve("codex", "")
	got, err := conn.Driver.Run(t.Context(), request(), agent.Hooks{})
	if err != io.EOF || got.Session != "" {
		t.Fatal(got, err)
	}
}
