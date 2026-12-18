package mcphttp

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type sink struct{ strings.Builder }

func (*sink) Close() error { return nil }
func reply(code int, kind, body string) *http.Response {
	r := &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
	r.Header.Set("Content-Type", kind)
	return r
}

const (
	addr             = "https://example.invalid/mcp"
	secret           = "offline-credential"
	jsonType         = "application/json"
	sse              = "text/event-stream"
	initReq          = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`
	initResult       = `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-11-25","capabilities":{}}}`
	initNotification = `{"jsonrpc":"2.0","method":"notifications/initialized"}`
	discover         = `{"jsonrpc":"2.0","id":"hello","method":"server/discover","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`
	call             = `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"look"}}`
	modern           = `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"日本語","_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`
	success          = `{"jsonrpc":"2.0","id":2,"result":{"content":[]}}`
	cancelMsg        = `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":2}}`
)

func exercise(t *testing.T, e Endpoint, lines ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	var out sink
	err := e.Serve(ctx, io.NopCloser(strings.NewReader(strings.Join(lines, "\n")+"\n")), &out)
	return out.String(), err
}

func TestLegacyHandshakeAndSSE(t *testing.T) {
	var methods []string
	e := Endpoint{URL: addr, Token: func(context.Context) (string, error) { return secret, nil }}
	e.Transport = transport(func(req *http.Request) (*http.Response, error) {
		if req.Header.Get("Authorization") != "Bearer "+secret || req.URL.String() != addr || req.Header.Get("Accept") != "application/json, text/event-stream" {
			t.Error("authorization or endpoint")
		}
		if l := len(methods); l >= 2 {
			if req.Header.Get("Mcp-Session-Id") != "id-1" || req.Header.Get("MCP-Protocol-Version") != "2025-11-25" {
				t.Error("missing session", l)
			}
		} else if req.Header.Get("Mcp-Session-Id") != "" {
			t.Error("premature session")
		}
		if req.Method == "DELETE" {
			methods = append(methods, "close")
			return reply(405, "", ""), nil
		}
		if req.Method != "POST" || req.Header.Get("Content-Type") != jsonType {
			t.Error("bad POST")
		}
		data, _ := io.ReadAll(req.Body)
		req.Body.Close()
		m, _ := parse(data)
		methods = append(methods, m.Method)
		switch m.Method {
		case "server/discover":
			return reply(400, "text/plain", "unsupported"), nil
		case "initialize":
			r := reply(200, jsonType+"; charset=utf-8", initResult)
			r.Header.Set("Mcp-Session-Id", "id-1")
			return r, nil
		case "notifications/initialized":
			return reply(202, "", ""), nil
		case "tools/call":
			return reply(200, sse, ": keep-alive\r\n\r\nevent: message\nid: id\ndata: {\"jsonrpc\":\"2.0\",\ndata:  \"method\":\"notifications/progress\"}\n\ndata: "+success+"\n\ndata: invalid\n\n"), nil
		}
		t.Error(m)
		return nil, io.EOF
	})
	out, err := exercise(t, e, discover, initReq, initNotification, call)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if err != nil || !slices.Equal(methods, []string{"server/discover", "initialize", "notifications/initialized", "tools/call", "close"}) || len(lines) != 4 || !strings.Contains(lines[0], "-32601") || lines[1] != initResult || !strings.Contains(lines[2], "notifications/progress") || lines[3] != success || strings.Contains(out, secret) {
		t.Fatal(out, err, methods)
	}
}

func TestModernHeadersAndStatelessResponse(t *testing.T) {
	e := Endpoint{URL: addr, Transport: transport(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Mcp-Name") != "=?base64?5pel5pys6Kqe?=" || r.Header.Get("Mcp-Method") != "tools/call" || r.Header.Get("Mcp-Protocol-Version") != "2026-07-28" || r.Header.Get("Authorization") != "" || r.Header.Get("Mcp-Session-Id") != "" {
			t.Error(r.Header)
		}
		return reply(200, jsonType, success), nil
	})}
	if out, err := exercise(t, e, modern); err != nil || out != success+"\n" {
		t.Fatal(out, err)
	}
}
func TestStringIDsMatchAfterDecoding(t *testing.T) {
	e := Endpoint{URL: addr, Transport: transport(func(req *http.Request) (*http.Response, error) {
		return reply(200, jsonType, `{"jsonrpc":"2.0","id":"h\u0065llo","result":{}}`), nil
	})}
	out, err := exercise(t, e, discover)
	if err != nil || !strings.Contains(out, `"result":{}`) {
		t.Fatal(out, err)
	}
	if key([]byte(`"1"`)) == key([]byte("1")) {
		t.Fatal("numeric and string IDs collide")
	}
}
