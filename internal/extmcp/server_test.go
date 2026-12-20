package extmcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/remote"
)

var now = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

type fakeBackend struct {
	calls []string
	value any
	err   error
}

func (f *fakeBackend) record(format string, a ...any) (any, error) {
	f.calls = append(f.calls, fmt.Sprintf(format, a...))
	return f.value, f.err
}

func (f *fakeBackend) ListThreads(_ context.Context, project, state string) (any, error) {
	return f.record("list %q %q", project, state)
}
func (f *fakeBackend) ShowThread(_ context.Context, id string) (any, error) {
	return f.record("show %q", id)
}
func (f *fakeBackend) ThreadStatus(_ context.Context, id string) (any, error) {
	return f.record("status %q", id)
}
func (f *fakeBackend) StartThread(_ context.Context, project, prompt, provider, model, mode string, worktree bool) (any, error) {
	return f.record("start %q %q %q %q %q %v", project, prompt, provider, model, mode, worktree)
}
func (f *fakeBackend) SendThread(_ context.Context, id, prompt, provider, model string) (any, error) {
	return f.record("send %q %q %q %q", id, prompt, provider, model)
}
func (f *fakeBackend) WaitThread(_ context.Context, id string, timeout int) (any, error) {
	return f.record("wait %q %d", id, timeout)
}
func (f *fakeBackend) ConfigureThread(_ context.Context, id, provider, model string) (any, error) {
	return f.record("configure %q %q %q", id, provider, model)
}
func (f *fakeBackend) PollEvents(_ context.Context, cursor uint64, limit int) (any, error) {
	return f.record("poll %d %d", cursor, limit)
}

func session(level remote.AccessLevel, scopes ...remote.Scope) remote.Session {
	return remote.Session{ID: "s", Level: level, Scopes: scopes, CreatedAt: now, LastUsedAt: now}
}

var (
	readOnly = session(remote.LevelReadOnly)
	writer   = session(remote.LevelStandard, remote.ScopeWrite)
	full     = session(remote.LevelFull)
)

type reply struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *rpcError       `json:"error"`
}

func handle(t *testing.T, s Server, sess remote.Session, raw string) (reply, bool) {
	t.Helper()
	out, ok := s.HandleJSONRPC(context.Background(), sess, now, []byte(raw))
	var r reply
	if ok {
		if err := json.Unmarshal(out, &r); err != nil || r.JSONRPC != "2.0" || (r.Error == nil) == (r.Result == nil) {
			t.Fatalf("%s: malformed reply %s", raw, out)
		}
	} else if out != nil {
		t.Fatalf("%s: notification produced %s", raw, out)
	}
	return r, ok
}

func TestRejectsMalformedMessages(t *testing.T) {
	cases := map[string]int{
		``:  codeParse,
		`{`: codeParse,
		"{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"ping\",\"x\":\"\xff\"}": codeParse,
		`[{"jsonrpc":"2.0","id":1,"method":"ping"}]`:                        codeInvalidRequest,
		`{"jsonrpc":"1.0","id":1,"method":"ping"}`:                          codeInvalidRequest,
		`{"id":1,"method":"ping"}`:                                          codeInvalidRequest,
		`{"jsonrpc":"2.0","id":1}`:                                          codeInvalidRequest,
		`{"jsonrpc":"2.0","id":null,"method":"ping"}`:                       codeInvalidRequest,
		`{"jsonrpc":"2.0","id":1.5,"method":"ping"}`:                        codeInvalidRequest,
		`{"jsonrpc":"2.0","id":{},"method":"ping"}`:                         codeInvalidRequest,
		`{"jsonrpc":"2.0","id":1,"method":7}`:                               codeInvalidRequest,
	}
	for raw, code := range cases {
		r, ok := handle(t, Server{}, full, raw)
		if !ok || r.Error == nil || r.Error.Code != code || string(r.ID) != "null" {
			t.Errorf("%s: got %v %+v", raw, ok, r)
		}
	}
}

func TestNotificationsGetNoReply(t *testing.T) {
	expired := full
	expired.LastUsedAt = now.Add(-remote.SessionIdleExpiry)
	for _, sess := range []remote.Session{full, expired} {
		for _, raw := range []string{
			`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
			`{"jsonrpc":"2.0","method":"tools/call","params":{"name":"hive_thread_start"}}`,
		} {
			b := &fakeBackend{}
			if _, ok := handle(t, Server{Backend: b}, sess, raw); ok || len(b.calls) != 0 {
				t.Errorf("%s: replied %v, calls %v", raw, ok, b.calls)
			}
		}
	}
}

func TestInactiveSessionIsRejected(t *testing.T) {
	expired := full
	expired.LastUsedAt = now.Add(-remote.SessionIdleExpiry)
	revoked := full
	revoked.RevokedAt = now
	for _, sess := range []remote.Session{expired, revoked, {Level: remote.LevelFull}} {
		r, _ := handle(t, Server{}, sess, `{"jsonrpc":"2.0","id":"a","method":"ping"}`)
		if r.Error == nil || r.Error.Code != codeSessionInactive || string(r.ID) != `"a"` {
			t.Errorf("%+v: got %+v", sess, r)
		}
	}
}

func TestInitializePingAndUnknownMethod(t *testing.T) {
	s := Server{ServerName: "hive", Version: "1.2.3"}
	r, _ := handle(t, s, readOnly, `{"jsonrpc":"2.0","id":7,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`)
	var init struct {
		ProtocolVersion string `json:"protocolVersion"`
		Capabilities    struct {
			Tools *struct{} `json:"tools"`
		} `json:"capabilities"`
		ServerInfo struct{ Name, Version string } `json:"serverInfo"`
	}
	if err := json.Unmarshal(r.Result, &init); err != nil || string(r.ID) != "7" || init.ProtocolVersion != "2024-11-05" ||
		init.Capabilities.Tools == nil || init.ServerInfo.Name != "hive" || init.ServerInfo.Version != "1.2.3" {
		t.Fatalf("initialize: %s %v", r.Result, err)
	}
	if r, _ := handle(t, s, readOnly, `{"jsonrpc":"2.0","id":8,"method":"ping"}`); string(r.Result) != "{}" {
		t.Fatalf("ping: %+v", r)
	}
	for _, method := range []string{"resources/list", "notifications/initialized"} {
		r, _ := handle(t, s, full, `{"jsonrpc":"2.0","id":9,"method":"`+method+`"}`)
		if r.Error == nil || r.Error.Code != codeMethodNotFound {
			t.Errorf("%s: got %+v", method, r)
		}
	}
}

func listTools(t *testing.T, sess remote.Session) []string {
	t.Helper()
	r, _ := handle(t, Server{}, sess, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	var result struct {
		Tools []struct {
			Name  string `json:"name"`
			Input schema `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(r.Result, &result); err != nil || result.Tools == nil {
		t.Fatalf("tools/list: %s %v", r.Result, err)
	}
	var names []string
	for _, tool := range result.Tools {
		if tool.Input.Type != "object" || tool.Input.Additional {
			t.Errorf("%s: open schema %+v", tool.Name, tool.Input)
		}
		names = append(names, tool.Name)
	}
	return names
}

func TestToolsListFollowsSessionScope(t *testing.T) {
	read := []string{"hive_thread_list", "hive_thread_show", "hive_thread_status", "hive_thread_wait", "hive_events_poll"}
	all := append(slices.Clone(read), "hive_thread_start", "hive_thread_send", "hive_thread_configure")
	cases := []struct {
		sess remote.Session
		want []string
	}{
		{readOnly, read},
		{session(remote.LevelReadOnly, remote.ScopeFull), read},
		{session(remote.LevelStandard, remote.ScopeRead), read},
		{writer, all},
		{full, all},
		{session(remote.LevelStandard, remote.ScopeSCM), nil},
	}
	for _, c := range cases {
		if got := listTools(t, c.sess); !slices.Equal(got, c.want) {
			t.Errorf("%s %v: got %v", c.sess.Level, c.sess.Scopes, got)
		}
	}
}

func call(t *testing.T, sess remote.Session, b *fakeBackend, params string) reply {
	t.Helper()
	r, _ := handle(t, Server{Backend: b}, sess, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":`+params+`}`)
	return r
}

type content struct {
	Content []struct{ Type, Text string } `json:"content"`
	IsError bool                          `json:"isError"`
}

func TestToolsCallReachesBackend(t *testing.T) {
	cases := []struct {
		sess   remote.Session
		params string
		want   string
	}{
		{readOnly, `{"name":"hive_thread_list"}`, `list "" ""`},
		{readOnly, `{"name":"hive_thread_list","arguments":{}}`, `list "" ""`},
		{readOnly, `{"name":"hive_thread_list","arguments":{"project":"/p","state":"running"}}`, `list "/p" "running"`},
		{readOnly, `{"name":"hive_thread_show","arguments":{"thread_id":"t1"}}`, `show "t1"`},
		{readOnly, `{"name":"hive_thread_status","arguments":{"thread_id":"t1"}}`, `status "t1"`},
		{readOnly, `{"name":"hive_thread_wait","arguments":{"thread_id":"t1"}}`, `wait "t1" 0`},
		{readOnly, `{"name":"hive_thread_wait","arguments":{"thread_id":"t1","timeout_sec":30}}`, `wait "t1" 30`},
		{readOnly, `{"name":"hive_events_poll"}`, `poll 0 0`},
		{readOnly, `{"name":"hive_events_poll","arguments":{"cursor":18446744073709551615,"limit":5}}`, `poll 18446744073709551615 5`},
		{writer, `{"name":"hive_thread_start","arguments":{"project":"/p","prompt":"hi"}}`, `start "/p" "hi" "" "" "" false`},
		{writer, `{"name":"hive_thread_start","arguments":{"project":"/p","prompt":"hi","provider":"codex","model":"m","mode":"auto","worktree":true}}`, `start "/p" "hi" "codex" "m" "auto" true`},
		{full, `{"name":"hive_thread_start","arguments":{"project":"/p","prompt":"hi","mode":"full-access"}}`, `start "/p" "hi" "" "" "full-access" false`},
		{session(remote.LevelStandard, remote.ScopeFull), `{"name":"hive_thread_start","arguments":{"project":"/p","prompt":"hi","mode":"full-access"}}`, `start "/p" "hi" "" "" "full-access" false`},
		{writer, `{"name":"hive_thread_send","arguments":{"thread_id":"t1","prompt":"go"}}`, `send "t1" "go" "" ""`},
		{writer, `{"name":"hive_thread_send","arguments":{"thread_id":"t1","prompt":"go","provider":"claude","model":"opus"}}`, `send "t1" "go" "claude" "opus"`},
		{writer, `{"name":"hive_thread_configure","arguments":{"thread_id":"t1","model":"m"}}`, `configure "t1" "" "m"`},
		{writer, `{"name":"hive_thread_configure","arguments":{"thread_id":"t1","provider":"codex"}}`, `configure "t1" "codex" ""`},
	}
	for _, c := range cases {
		b := &fakeBackend{value: map[string]string{"ok": "yes"}}
		r := call(t, c.sess, b, c.params)
		var got content
		if r.Error != nil || json.Unmarshal(r.Result, &got) != nil {
			t.Errorf("%s: %+v", c.params, r)
			continue
		}
		if !slices.Equal(b.calls, []string{c.want}) || got.IsError || len(got.Content) != 1 ||
			got.Content[0].Type != "text" || got.Content[0].Text != `{"ok":"yes"}` {
			t.Errorf("%s: calls %v, result %+v", c.params, b.calls, got)
		}
	}
}

func TestToolsCallReportsBackendFailure(t *testing.T) {
	cases := []struct {
		b    *fakeBackend
		want string
	}{
		{&fakeBackend{err: errors.New("thread t1 not found")}, "thread t1 not found"},
		{&fakeBackend{value: make(chan int)}, "json: unsupported type: chan int"},
	}
	for _, c := range cases {
		r := call(t, readOnly, c.b, `{"name":"hive_thread_show","arguments":{"thread_id":"t1"}}`)
		var got content
		if r.Error != nil || json.Unmarshal(r.Result, &got) != nil || !got.IsError || got.Content[0].Text != c.want {
			t.Errorf("%s: %+v", c.want, r)
		}
	}
}

func TestToolsCallRejects(t *testing.T) {
	start := func(args string) string { return `{"name":"hive_thread_start","arguments":` + args + `}` }
	cases := []struct {
		sess   remote.Session
		params string
		code   int
	}{
		{full, `null`, codeInvalidParams},
		{full, `[]`, codeInvalidParams},
		{full, `{"name":5}`, codeInvalidParams},
		{full, `{"name":"thread_list"}`, codeInvalidParams},
		{full, `{"arguments":{}}`, codeInvalidParams},
		// Scope is checked before arguments are examined.
		{readOnly, start(`{"project":"/p","prompt":"hi"}`), codeForbidden},
		{readOnly, start(`7`), codeForbidden},
		{session(remote.LevelReadOnly, remote.ScopeWrite), `{"name":"hive_thread_send","arguments":{"thread_id":"t","prompt":"p"}}`, codeForbidden},
		{session(remote.LevelStandard, remote.ScopeSCM), `{"name":"hive_thread_list"}`, codeForbidden},
		{writer, start(`{"project":"/p","prompt":"hi","mode":"full-access"}`), codeForbidden},
		{full, start(`null`), codeInvalidParams},
		{full, start(`7`), codeInvalidParams},
		{full, start(`[]`), codeInvalidParams},
		{full, start(`{"prompt":"hi"}`), codeInvalidParams},
		{full, start(`{"project":"/p","prompt":"  "}`), codeInvalidParams},
		{full, start(`{"project":"/p","prompt":"hi","extra":1}`), codeInvalidParams},
		{full, start(`{"project":"/p","Prompt":"hi"}`), codeInvalidParams},
		{full, start(`{"project":"/p","prompt":"hi","model":null}`), codeInvalidParams},
		{full, start(`{"project":"/p","prompt":"hi","worktree":"yes"}`), codeInvalidParams},
		{full, start(`{"project":"/p","prompt":1}`), codeInvalidParams},
		{full, start(`{"project":"/p","prompt":"hi","mode":"bypass"}`), codeInvalidParams},
		{full, start(`{"project":"/p","prompt":"hi","mode":""}`), codeInvalidParams},
		{full, `{"name":"hive_thread_show","arguments":{"thread_id":""}}`, codeInvalidParams},
		{full, `{"name":"hive_thread_show","arguments":{"thread_id":"t","prompt":"p"}}`, codeInvalidParams},
		{full, `{"name":"hive_thread_wait","arguments":{"thread_id":"t","timeout_sec":-1}}`, codeInvalidParams},
		{full, `{"name":"hive_thread_wait","arguments":{"thread_id":"t","timeout_sec":1.5}}`, codeInvalidParams},
		{full, `{"name":"hive_events_poll","arguments":{"cursor":-1}}`, codeInvalidParams},
		{full, `{"name":"hive_events_poll","arguments":{"limit":-1}}`, codeInvalidParams},
		{full, `{"name":"hive_thread_configure","arguments":{"thread_id":"t"}}`, codeInvalidParams},
		{full, `{"name":"hive_thread_configure","arguments":{"thread_id":"t","provider":" ","model":""}}`, codeInvalidParams},
	}
	for _, c := range cases {
		b := &fakeBackend{}
		r := call(t, c.sess, b, c.params)
		if r.Error == nil || r.Error.Code != c.code || string(r.ID) != "3" || len(b.calls) != 0 {
			t.Errorf("%s: got %+v, calls %v", c.params, r, b.calls)
		}
	}
}
