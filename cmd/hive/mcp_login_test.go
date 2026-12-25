package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/infra/mcpauth"
	"github.com/Koki-Taniguchi/hive/internal/infra/upstream"
)

type localCallback struct {
	once   sync.Once
	conns  chan net.Conn
	closed chan struct{}
}

func testCallback() *localCallback {
	return &localCallback{conns: make(chan net.Conn, 1), closed: make(chan struct{})}
}
func (l *localCallback) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}
func (l *localCallback) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 48181} }
func (l *localCallback) Close() error   { l.once.Do(func() { close(l.closed) }); return nil }

const redirectTest = "http://127.0.0.1:48181/callback"
const codeTest = "?code=example&state=fixed"

func TestDefaultBrowserCallback(t *testing.T) {
	// Drive a real HTTP handler over net.Pipe, without a network listener.
	l := testCallback()
	var log bytes.Buffer
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	client, server := net.Pipe()
	defer client.Close()
	l.conns <- server
	result := make(chan error, 1)
	flow := loginFlow{
		listen: func(network, address string) (net.Listener, error) {
			if network != "tcp4" || address != "127.0.0.1:0" {
				t.Fatal(network, address)
			}
			return l, nil
		},
		open: func(ctx context.Context, auth string) error {
			if auth != "https://auth.invalid/authorize" {
				t.Fatal(auth)
			}
			go func() {
				req, _ := http.NewRequest("GET", redirectTest+codeTest, nil)
				if err := req.Write(client); err != nil {
					result <- err
					return
				}
				res, err := http.ReadResponse(bufio.NewReader(client), req)
				if err == nil {
					data, _ := io.ReadAll(res.Body)
					res.Body.Close()
					if res.StatusCode != 200 || bytes.Contains(data, []byte("example")) || res.Header.Get("Cache-Control") != "no-store" {
						err = errors.New("unsafe response")
					}
				}
				result <- err
			}()
			return nil
		}, out: &log,
	}
	err := flow.authorize(ctx, mcpOptions{}, func(ctx context.Context, redirect string, follow mcpauth.Consent) error {
		if redirect != redirectTest {
			t.Fatal(redirect)
		}
		got, err := follow(ctx, mcpauth.Authorization{URL: "https://auth.invalid/authorize", Redirect: redirect, State: "fixed", Issuer: "https://auth.invalid"})
		if err != nil || got != redirect+codeTest {
			t.Fatal(got, err)
		}
		return nil
	})
	if err != nil || strings.Contains(log.String(), "example") {
		t.Fatal(err, log.String())
	}
	if err = <-result; err != nil {
		t.Fatal(err)
	}
}

func TestBrowserCallbackRejectsInvalidRequests(t *testing.T) {
	a := mcpauth.Authorization{Redirect: redirectTest, State: "fixed"}
	done := make(chan string, 1)
	h := callbackHandler(a, done)
	for _, tc := range []struct {
		method, address string
		want            int
	}{
		{"POST", redirectTest + codeTest, 400}, {"GET", redirectTest + "?state=wrong", 400},
		{"GET", "http://local.invalid/callback" + codeTest, 400},
		{"GET", redirectTest + codeTest, 200}, {"GET", redirectTest + codeTest, 409},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.address, nil))
		if rec.Code != tc.want {
			t.Fatal(rec.Code, tc)
		}
	}
	l := testCallback()
	l.Close()
	if _, err := waitCallback(t.Context(), l, a); err == nil {
		t.Fatal("closed listener")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := waitCallback(ctx, testCallback(), a); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestHeadlessLogin(t *testing.T) {
	w := setup(t)
	isolate(t, w)
	t.Chdir(w.dir)
	invoke(t, 0, "mcp", "add", "test", "--url", "https://mcp.invalid", "--oauth")
	invoke(t, 1, "mcp", "login", "missing")
	invoke(t, 1, "mcp", "login", "test", "--callback-port", "65536")
	invoke(t, 1, "mcp", "login", "test", "--callback-port", "-1")
	invoke(t, 0, "mcp", "logout", "test")
	if err := openAuthorization(t.Context(), "https://example.invalid"); err == nil {
		t.Fatal("browser outside isolated PATH")
	}
	var log bytes.Buffer
	flow := loginFlow{out: &log}
	flow.listen = func(string, string) (net.Listener, error) { return nil, io.EOF }
	login := func(ctx context.Context, redirect string, follow mcpauth.Consent) error {
		got, err := follow(ctx, mcpauth.Authorization{URL: "https://auth.invalid/login", Redirect: redirect, Issuer: "https://auth.invalid"})
		if err == nil && got != redirectTest+codeTest {
			t.Fatal(got)
		}
		return err
	}
	if err := flow.authorize(t.Context(), mcpOptions{}, login); err == nil {
		t.Fatal("no port")
	}
	flow.listen = func(string, string) (net.Listener, error) { return testCallback(), nil }
	flow.open = func(context.Context, string) error { return io.EOF }
	if err := flow.authorize(t.Context(), mcpOptions{}, login); err == nil {
		t.Fatal("no browser")
	}
	for _, port := range []int{0, 48181} {
		flow.in = strings.NewReader(redirectTest + codeTest + "\n")
		if err := flow.authorize(t.Context(), mcpOptions{port: port, headless: true}, login); err != nil || strings.Contains(log.String(), codeTest) || !strings.Contains(log.String(), "auth.invalid/login") {
			t.Fatal(log.String(), err)
		}
	}
	if _, err := readCallback(t.Context(), strings.NewReader("")); !errors.Is(err, mcpauth.ErrCallback) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	r, wri := io.Pipe()
	defer r.Close()
	defer wri.Close()
	if _, err := readCallback(ctx, r); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	flow.listen = func(string, string) (net.Listener, error) { return nil, fmt.Errorf("disabled") }
	if err := flow.run(t.Context(), upstream.Settings{Home: os.Getenv("HIVE_HOME")}, mcpOptions{name: "test", op: "login", scope: w.dir}); err == nil || !strings.Contains(err.Error(), "--no-browser") {
		t.Fatal(err)
	}
}

func TestConnectRelaysToRegisteredServer(t *testing.T) {
	w := setup(t)
	isolate(t, w)
	t.Chdir(w.dir)
	invoke(t, 0, "mcp", "add", "echo", "--", "/bin/cat")
	invoke(t, 0, "mcp", "add", "locked", "--url", "https://mcp.invalid", "--oauth")
	invoke(t, 1, "mcp", "connect")
	invoke(t, 1, "mcp", "connect", "missing")
	invoke(t, 1, "mcp", "connect", "locked")
	const message = `{"jsonrpc":"2.0","id":1,"method":"ping"}` + "\n"
	var out strings.Builder
	if err := manageMCP(t.Context(), []string{"connect", "echo"}, strings.NewReader(message), &out); err != nil || out.String() != message {
		t.Fatal(err, out.String())
	}
	// The caller still waits for an answer when the server ends.
	invoke(t, 0, "mcp", "add", "gone", "--", "/usr/bin/false")
	open, caller := io.Pipe()
	defer caller.Close()
	if err := manageMCP(t.Context(), []string{"connect", "gone"}, open, io.Discard); err == nil {
		t.Fatal("a failed server was not reported")
	}
	policy := filepath.Join(t.TempDir(), "policy.json")
	if err := os.WriteFile(policy, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HIVE_MANAGED_POLICY", policy)
	if err := manageMCP(t.Context(), []string{"connect", "echo"}, strings.NewReader(message), io.Discard); err == nil {
		t.Fatal("connected under an invalid policy")
	}
}
