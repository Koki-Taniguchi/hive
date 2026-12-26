package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

type envelope struct {
	JSONRPC string
	ID      json.RawMessage
	Error   *struct {
		Code    int
		Message string
	}
	Result json.RawMessage
}

func checkEnvelope(t *testing.T, line, id string, code int) json.RawMessage {
	t.Helper()
	var reply envelope
	if json.Unmarshal([]byte(line), &reply) != nil || reply.JSONRPC != "2.0" || string(reply.ID) != id {
		t.Fatal(line)
	}
	if code == 0 {
		if reply.Error != nil || len(reply.Result) == 0 {
			t.Fatal(line)
		}
	} else if reply.Error == nil || reply.Error.Code != code || reply.Error.Message == "" || reply.Result != nil {
		t.Fatal(line, code)
	}
	return reply.Result
}

func TestErrorCodesAndReplyIDs(t *testing.T) {
	for _, tc := range []struct {
		name, request, id string
		code              int
		active            bool
	}{
		{"parse", "{", "null", -32700, false},
		{"bad_version", `{"jsonrpc":"1.0","method":"ping","id":7}`, "null", -32600, false},
		{"missing_method", `{"jsonrpc":"2.0","id":9}`, "null", -32600, false},
		{"bad_id", `{"jsonrpc":"2.0","id":false,"method":"ping"}`, "null", -32600, false},
		{"version_required", `{"jsonrpc":"2.0","method":"initialize","params":{},"id":7}`, "7", -32602, false},
		{"before_init", list, `"list"`, -32002, false},
		{"expired_grant", list, `"list"`, -32001, true},
		{"method", `{"jsonrpc":"2.0","method":"notImplemented","id":"n"}`, `"n"`, -32601, true},
		{"unknown_tool", `{"jsonrpc":"2.0","method":"tools/call","params":{"name":"unknown"},"id":9}`, "9", -32602, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := []string{tc.request}
			if tc.active {
				req = []string{hello, ready, tc.request}
			}
			b := &backend{access: policy.Tools{Enabled: tc.code != -32001}}
			lines := transcript(t, b, req...)
			if len(b.got) != 0 {
				t.Fatal("rejected request reached backend")
			}
			checkEnvelope(t, lines[len(lines)-1], tc.id, tc.code)
		})
	}
}

func TestMalformedMessageCannotWriteMemory(t *testing.T) {
	const write = `{"jsonrpc":"2.0","method":"tools/call","id":9,"params":{"name":"memory_write","arguments":{"name":"n","text":"abc","revision":0}}}`
	for _, tc := range []struct{ name, line string }{
		{"invalid_utf8", strings.Replace(write, "abc", "a\xffb", 1)},
		{"leading_nbsp", "\u00a0" + write},
		{"trailing_formfeed", write + "\f"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := &backend{access: policy.Tools{Enabled: true, Project: true, Write: true}}
			got := transcript(t, b, hello, ready, tc.line, "\t "+write+" \t\r")
			if len(got) != 3 || len(b.got) != 1 || b.got[0].Text != "abc" {
				t.Fatal("only the valid write should reach the backend", b.got, got)
			}
			checkEnvelope(t, got[1], "null", -32700)
			checkEnvelope(t, got[2], "9", 0)
		})
	}
}

func TestNegotiationReturnsSupportedVersionAndCapabilities(t *testing.T) {
	for _, version := range []string{"2024-11-05", "2025-03-26", "2025-06-18", "2025-11-25", "future"} {
		t.Run(version, func(t *testing.T) {
			req := strings.Replace(hello, "2025-06-18", version, 1)
			raw := checkEnvelope(t, transcript(t, &backend{}, req)[0], "1", 0)
			var init struct {
				ProtocolVersion string
				Capabilities    map[string]json.RawMessage
				ServerInfo      struct{ Name, Version string }
			}
			want := version
			if want == "future" {
				want = "2025-11-25"
			}
			if json.Unmarshal(raw, &init) != nil || init.ProtocolVersion != want || string(init.Capabilities["tools"]) != "{}" || init.ServerInfo.Name != "hive" || init.ServerInfo.Version == "" {
				t.Fatal(string(raw))
			}
		})
	}
}

func TestOnlyInitializedNotificationAfterHandshakeUnlocksTools(t *testing.T) {
	b := &backend{access: policy.Tools{Enabled: true}}
	lines := transcript(t, b, ready, hello, list, `{"jsonrpc":"2.0","method":"notifications/cancelled"}`, list, ready, list)
	if len(lines) != 4 {
		t.Fatal(lines)
	}
	checkEnvelope(t, lines[1], `"list"`, -32002)
	checkEnvelope(t, lines[2], `"list"`, -32002)
	raw := checkEnvelope(t, lines[3], `"list"`, 0)
	var result struct{ Tools []tool }
	if json.Unmarshal(raw, &result) != nil || len(result.Tools) != 2 || result.Tools[0].Name != "thread_read" || result.Tools[1].Name != "update_steps" {
		t.Fatal(string(raw))
	}
}

func TestPingPreservesStringAndIntegerIDs(t *testing.T) {
	for _, id := range []string{"0", "9", "-1", "9223372036854775807", "-9223372036854775808", `"token"`} {
		raw := fmt.Sprintf(`{"jsonrpc":"2.0","method":"ping","id":%s}`, id)
		if got := checkEnvelope(t, transcript(t, &backend{}, raw)[0], id, 0); string(got) != "{}" {
			t.Fatal(string(got))
		}
	}
}

func TestFrameBelowOneMiBIsAccepted(t *testing.T) {
	base := `{"jsonrpc":"2.0","method":"ping","id":9}`
	line := base + strings.Repeat(" ", (1<<20)-len(base)-1)
	checkEnvelope(t, transcript(t, &backend{}, line)[0], "9", 0)
}

type deniedBackend struct{ backend }

func (*deniedBackend) ToolAccess(context.Context, agent.Grant) (policy.Tools, error) {
	return policy.Tools{Enabled: true}, errors.New("sensitive error")
}
func TestAccessErrorInvalidatesAnyPartialGrant(t *testing.T) {
	b := new(deniedBackend)
	var out strings.Builder
	err := (Server{API: b}).Serve(t.Context(), strings.NewReader(hello+"\n"+ready+"\n"+list), &out)
	if err != nil || strings.Contains(out.String(), "sensitive") {
		t.Fatal(err, out.String())
	}
	checkEnvelope(t, strings.Split(out.String(), "\n")[1], `"list"`, -32001)
}

func TestRefusedToolTellsTheReasonAndNothingElse(t *testing.T) {
	err := fmt.Errorf("private: %w", agent.Refusal("8 children are already running"))
	result := toolResult(nil, err)
	if text := result["content"].([]object)[0]["text"]; text != "Refused: 8 children are already running." || result["isError"] != true {
		t.Fatal(result)
	}
}

func TestSuccessAndErrorToolContent(t *testing.T) {
	for _, tc := range []struct {
		name   string
		value  any
		err    error
		failed bool
	}{
		{"success", object{"value": "ok"}, nil, false},
		{"plain", agent.PlainText(`{"value":"ok"}`), nil, false},
		{"backend", "private", errors.New("private"), true},
		{"unencodable", make(chan string), nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := toolResult(tc.value, tc.err)
			parts, ok := result["content"].([]object)
			if !ok || len(parts) != 1 || parts[0]["type"] != "text" || result["isError"] != tc.failed {
				t.Fatal(result)
			}
			text, _ := parts[0]["text"].(string)
			if text == "" || strings.Contains(text, "private") || (!tc.failed && text != `{"value":"ok"}`) {
				t.Fatal(result)
			}
		})
	}
}
