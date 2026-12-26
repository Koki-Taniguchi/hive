package mcphttp

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

type broken struct{}

func (broken) Close() error              { return nil }
func (broken) Read([]byte) (int, error)  { return 0, errors.New(secret) }
func (broken) Write([]byte) (int, error) { return 0, errors.New(secret) }

func TestRemoteFailuresStayPrivate(t *testing.T) {
	cases := []*http.Response{
		reply(404, "text/plain", secret), reply(401, "", secret), reply(403, "", secret), reply(202, jsonType, ""),
		reply(200, "not/a/type", secret), reply(200, "text/plain", ""), reply(200, jsonType, `{"jsonrpc":"2.0","id":2,"result":"offline-credential"}`),
		reply(200, jsonType, "{}"), reply(200, jsonType, initResult), reply(200, jsonType, cancelMsg),
		reply(400, jsonType, success), reply(200, sse, "data: "+call+"\n\n"),
		reply(200, sse, "data: "+cancelMsg+"\n\n"), reply(307, "", ""),
		reply(200, jsonType, ""), nil,
	}
	cases[13].Header.Set("Location", "https://redirect.invalid/secrets")
	cases[14].Body = broken{}
	for i, response := range cases {
		n := 0
		e := Endpoint{URL: addr, Transport: transport(func(req *http.Request) (*http.Response, error) {
			n++
			if req.URL.String() != addr {
				t.Error("redirect followed")
			}
			if response == nil {
				return nil, errors.New(secret)
			}
			return response, nil
		}), Token: func(context.Context) (string, error) { return secret, nil }}
		got, err := exercise(t, e, modern)
		if n != 1 || err != nil || !strings.Contains(got, `"id":2`) || !strings.Contains(got, `"code":-32000`) || strings.Contains(got, secret) {
			t.Fatal(i, n, got, err)
		}
	}
	var out sink
	if err := (Endpoint{URL: "http://external.invalid"}).Serve(t.Context(), nil, nil); !errors.Is(err, ErrProtocol) {
		t.Fatal(err)
	}
	if _, _, err := (Endpoint{URL: "://bad"}).request(t.Context(), http.Header{}, nil); !errors.Is(err, ErrProtocol) {
		t.Fatal(err)
	}
	e := Endpoint{URL: addr, Token: func(context.Context) (string, error) { return "", errors.New(secret) }}
	if got, err := exercise(t, e, modern); err != nil || strings.Contains(got, secret) || !strings.Contains(got, "authorization required") {
		t.Fatal(got, err)
	}
	if err := e.Serve(t.Context(), broken{}, &out); !errors.Is(err, ErrProtocol) {
		t.Fatal(err)
	}
	e.Transport = transport(func(*http.Request) (*http.Response, error) { return reply(200, jsonType, success), nil })
	e.Token = nil
	if err := e.Serve(t.Context(), io.NopCloser(strings.NewReader(modern)), broken{}); !errors.Is(err, errOutput) {
		t.Fatal(err)
	}
	if err := (&bridge{dst: &out}).write([]byte("bad")); !errors.Is(err, ErrProtocol) {
		t.Fatal(err)
	}
}

func TestMalformedMessagesAndHeaders(t *testing.T) {
	for _, line := range []string{
		"[1]", `{"jsonrpc":"1.0"}`, `{"jsonrpc":"2.0","method":"ping","id":false}`,
		`{"jsonrpc":"2.0","id":true,"method":"hello"}`, `{"jsonrpc":"2.0","id":1,"method":"bad\nheader"}`,
		`{"jsonrpc":"2.0","id":1}`, `{"jsonrpc":"2.0","method":"ping","result":{}}`,
		`{"jsonrpc":"2.0","method":"initialize"}`, call, success,
	} {
		if _, err := exercise(t, Endpoint{URL: addr}, line); !errors.Is(err, ErrProtocol) {
			t.Fatal(line, err)
		}
	}
	q, _ := parse([]byte(modern))
	q.Params.Meta.Version = "x\nbad"
	if q.headers(http.Header{}) == nil {
		t.Fatal("malformed version")
	}
	e := Endpoint{URL: addr}
	q.Params.Meta.Version = "2026-07-28"
	q.Method = "resources/read"
	if _, err := (&bridge{endpoint: e}).exchange(t.Context(), session{}, q, nil); !errors.Is(err, ErrProtocol) {
		t.Fatal(err)
	}
	q.Params.URI = "a/b"
	h := http.Header{}
	if q.headers(h) != nil || h.Get("Mcp-Name") != "a/b" {
		t.Fatal(h)
	}
	for _, name := range []string{"=?" + "base64?hello?=", " before", "after ", "line\nnext", "\t"} {
		if !strings.HasPrefix(mirroredName(name), "=?base64?") || mirroredName(name) == name || strings.ContainsAny(mirroredName(name), "\t\n") {
			t.Fatal(name)
		}
	}
	frame := "data:" + strings.Repeat("x", limit/2) + "\n"
	if err := events(strings.NewReader(frame+frame+"\n"), nil); !errors.Is(err, ErrProtocol) {
		t.Fatal(err)
	}
}

func TestSessionRejectsInvalidHandshake(t *testing.T) {
	for _, r := range []*http.Response{reply(200, jsonType, initResult), reply(200, jsonType, success), reply(200, jsonType, `{"jsonrpc":"2.0","id":1,"result":{}}`)} {
		r.Header.Set("Mcp-Session-Id", "not valid")
		e := Endpoint{URL: addr, Transport: transport(func(req *http.Request) (*http.Response, error) { return r, nil })}
		out, err := exercise(t, e, initReq)
		if err != nil || !strings.Contains(out, "error") {
			t.Fatal(out, err)
		}
	}
	e := Endpoint{URL: addr, Transport: transport(func(req *http.Request) (*http.Response, error) { return reply(200, jsonType, initResult), nil })}
	for _, next := range []string{initReq, initNotification} {
		if _, err := exercise(t, e, initReq, next); !errors.Is(err, ErrProtocol) {
			t.Fatal(next, err)
		}
	}
}

func TestCancelInFlightAndDuplicate(t *testing.T) {
	for _, next := range []string{cancelMsg, modern} {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		started := make(chan struct{})
		var once sync.Once
		e := Endpoint{URL: addr, Transport: transport(func(req *http.Request) (*http.Response, error) {
			once.Do(func() { close(started) })
			<-req.Context().Done()
			return nil, context.Canceled
		})}
		r, w := io.Pipe()
		defer r.Close()
		defer w.Close()
		done := make(chan error, 1)
		var out sink
		go func() { done <- e.Serve(ctx, r, &out) }()
		if _, err := io.WriteString(w, modern+"\n"); err != nil {
			t.Fatal(err)
		}
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatal("not delivered")
		}
		if _, err := io.WriteString(w, next+"\n"); err != nil {
			t.Fatal(err)
		}
		w.Close()
		err := <-done
		if ctx.Err() != nil || (next == modern) != errors.Is(err, ErrProtocol) || out.Len() != 0 {
			t.Fatal(next, err, out.String())
		}
	}
}

// stuck is an output whose reader stopped reading and that cannot be closed.
type stuck struct{ entered chan struct{} }

func (s stuck) Write([]byte) (int, error) { close(s.entered); select {} }
func (stuck) Close() error                { return nil }

func TestCancelWithBlockedOutput(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	e := Endpoint{URL: addr, Transport: transport(func(*http.Request) (*http.Response, error) { return reply(200, jsonType, success), nil })}
	r, w := io.Pipe()
	defer w.Close()
	out, done := stuck{make(chan struct{})}, make(chan error, 1)
	go func() { done <- e.Serve(ctx, r, out) }()
	if _, err := io.WriteString(w, modern+"\n"); err != nil {
		t.Fatal(err)
	}
	<-out.entered
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("still waits for the blocked write")
	}
}
