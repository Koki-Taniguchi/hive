package upstream

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/infra/mcpauth"
	"github.com/Koki-Taniguchi/hive/internal/mcpconfig"
)

func TestScopedOAuthGateway(t *testing.T) {
	ctx := t.Context()
	s := settings(t)
	const project = "/project"
	a := mcpconfig.Server{URL: "https://tools.invalid/mcp", OAuth: &mcpconfig.OAuth{ClientID: "app"}}
	if err := s.Change(ctx, "", "web", "add", a); err != nil {
		t.Fatal(err)
	}
	if err := s.Change(ctx, project, "web", "add", a); err != nil {
		t.Fatal(err)
	}
	acct, err := s.Account(project, "web", os.LookupEnv)
	if err != nil || acct.Scope != project {
		t.Fatal(err)
	}
	inherited, err := s.Account("/elsewhere", "web", nil)
	if err != nil || inherited.Scope != "" {
		t.Fatal(err)
	}
	if _, err = s.Account("", "absent", nil); err == nil {
		t.Fatal("unknown account")
	}
	authCalls := 0
	tr := roundtrip(func(req *http.Request) (*http.Response, error) {
		data := ""
		status := 200
		switch req.URL.Path {
		case "/mcp":
			if req.Method == "GET" {
				status = 401
				break
			}
			if req.Header.Get("Authorization") != "Bearer offline-value" {
				t.Error("unauthorized")
			}
			authCalls++
			data = `{"jsonrpc":"2.0","id":4,"result":{}}`
		case "/.well-known/oauth-protected-resource/mcp":
			data = `{"resource":"https://tools.invalid/mcp","authorization_servers":["https://account.invalid"]}`
		case "/.well-known/oauth-authorization-server":
			data = `{"issuer":"https://account.invalid","authorization_endpoint":"https://account.invalid/login","token_endpoint":"https://account.invalid/token","code_challenge_methods_supported":["S256"]}`
		case "/token":
			data = `{"access_token":"offline-value","token_type":"Bearer"}`
		default:
			t.Error("unexpected URL", req.URL.String())
		}
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(data))}, nil
	})
	acct.Transport = tr
	g := Gateway{Settings: s, Transport: tr}
	before := g.Snapshot()
	if err = acct.Login(ctx, "http://127.0.0.1:47111/callback", func(ctx context.Context, v mcpauth.Authorization) (string, error) {
		return v.Redirect + "?code=sample&state=" + url.QueryEscape(v.State), nil
	}); err != nil {
		t.Fatal(err)
	}
	if rows, err := s.List(project, os.LookupEnv); err != nil || len(rows) != 1 || rows[0].State != "authorized" {
		t.Fatal(rows, err)
	}
	after := g.Snapshot()
	if before(project, project).Identity != "" || after("/elsewhere", "/elsewhere").Identity != "" {
		t.Fatal("scope leaked")
	}
	set := after(project, project)
	if set.Identity == "" || set.Servers["web"] == nil || set.Warning != "" {
		t.Fatal(set.Warning)
	}
	call := func() string {
		var out sink
		if err := set.Servers["web"](ctx, io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":4,"method":"server/discover","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`)), &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if !strings.Contains(call(), "result") || authCalls != 1 {
		t.Fatal(authCalls)
	}
	if err := s.Change(ctx, project, "web", "remove", mcpconfig.Server{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(call(), "authorization required") || authCalls != 1 || mcpauth.Snapshot(s.Home).Has(acct) {
		t.Fatal("grant persisted")
	}
	if v, err := acct.Token(ctx); v != "" || !errors.Is(err, mcpauth.ErrLogin) {
		t.Fatal(err)
	}
	if err := s.Change(ctx, project, "web", "disable", mcpconfig.Server{}); err != nil {
		t.Fatal(err)
	}
	if err := s.Change(ctx, "", "web", "disable", mcpconfig.Server{}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Account("", "web", os.LookupEnv); err == nil {
		t.Fatal("disabled login")
	}
	if err = os.WriteFile(filepath.Join(s.Home, settingsFile), []byte("bad"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Account("", "web", os.LookupEnv); err == nil {
		t.Fatal("corrupt settings")
	}
}
