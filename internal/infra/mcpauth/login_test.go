package mcpauth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/mcpconfig"
)

const (
	serviceURL   = "https://tools.invalid/mcp"
	issuerURL    = "https://id.invalid/tenant"
	redirectURL  = "http://127.0.0.1:17777/callback"
	metadataURL  = "https://tools.invalid/.well-known/oauth-protected-resource/mcp"
	asURL        = "https://id.invalid/.well-known/oauth-authorization-server/tenant"
	authorizeURL = "https://id.invalid/authorize"
	registerURL  = "https://id.invalid/register"
	tokenURL     = "https://id.invalid/token"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func response(code int, data any) *http.Response {
	raw, _ := json.Marshal(data)
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(string(raw))), Header: http.Header{}}
}
func serverMetadata() metadata {
	return metadata{Issuer: issuerURL, Authorization: authorizeURL, Token: tokenURL, Register: registerURL, PKCE: []string{"S256"}, Methods: []string{"none"}, ResponseIssuer: true}
}
func account(t *testing.T) Account {
	t.Helper()
	return Account{Name: "tools", Scope: "/project", Home: filepath.Join(t.TempDir(), "hive"), Server: mcpconfig.Resolved{Spec: mcpconfig.Server{URL: serviceURL, OAuth: &mcpconfig.OAuth{}}}}
}
func callback(auth Authorization) string {
	return auth.Redirect + "?" + url.Values{"code": {"dummy-code"}, "state": {auth.State}, "iss": {auth.Issuer}}.Encode()
}

func TestAuthorizationAndConcurrentRefresh(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(1234567, 0)
	a := account(t)
	a.Now = func() time.Time { return now }
	var tokens atomic.Int64
	var observed string
	a.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
		if req.Header.Get("Authorization") != "" || req.URL.RawQuery != "" {
			t.Error("unexpected authentication or URL data")
		}
		switch req.URL.String() {
		case serviceURL:
			r := response(401, nil)
			r.Header.Add("WWW-Authenticate", `Basic realm="test"`)
			r.Header.Add("WWW-Authenticate", `Bearer error="invalid_token", resource_metadata="https://tools.invalid/protected", scope="read write"`)
			return r, nil
		case "https://tools.invalid/protected":
			return response(200, protected{Resource: serviceURL, Issuers: []string{issuerURL}, Scopes: []string{"other"}}), nil
		case asURL:
			return response(200, serverMetadata()), nil
		case registerURL:
			var data struct {
				Redirect []string `json:"redirect_uris"`
				Method   string   `json:"token_endpoint_auth_method"`
			}
			if req.Method != "POST" || json.NewDecoder(req.Body).Decode(&data) != nil || len(data.Redirect) != 1 || data.Redirect[0] != redirectURL || data.Method != "none" {
				t.Error(data)
			}
			return response(201, map[string]string{"client_id": "app"}), nil
		case tokenURL:
			if req.ParseForm() != nil || req.Method != "POST" || req.Form.Get("resource") != serviceURL || req.Form.Get("client_id") != "app" {
				t.Error("wrong token request")
			}
			switch tokens.Add(1) {
			case 1:
				verifier := req.Form.Get("code_verifier")
				digest := sha256.Sum256([]byte(verifier))
				if len(verifier) < 43 || len(verifier) > 128 || base64.RawURLEncoding.EncodeToString(digest[:]) != observed || req.Form.Get("grant_type") != "authorization_code" || req.Form.Get("redirect_uri") != redirectURL || req.Form.Get("code") != "dummy-code" {
					t.Error("bad proof")
				}
				return response(200, map[string]any{"token_type": "Bearer", "access_token": "first", "refresh_token": "rotate", "expires_in": 120}), nil
			case 2:
				if req.Form.Get("grant_type") != "refresh_token" || req.Form.Get("refresh_token") != "rotate" {
					t.Error("missing refresh")
				}
				return response(200, map[string]any{"token_type": "bearer", "access_token": "second", "refresh_token": "new", "expires_in": 100}), nil
			case 3:
				if req.Form.Get("refresh_token") != "new" {
					t.Error("missed rotation")
				}
				return response(200, map[string]any{"token_type": "bearer", "access_token": "third", "expires_in": 300}), nil
			case 4:
				if req.Form.Get("refresh_token") != "new" {
					t.Error("lost existing refresh")
				}
				return response(200, map[string]any{"token_type": "bearer", "access_token": "fourth"}), nil
			}
		}
		t.Error("unexpected request", req.URL.String())
		return nil, io.EOF
	})
	if Snapshot(a.Home).Has(a) {
		t.Fatal("phantom account")
	}
	if _, err := a.Token(ctx); !errors.Is(err, ErrLogin) {
		t.Fatal(err)
	}
	err := a.Login(ctx, redirectURL, func(_ context.Context, auth Authorization) (string, error) {
		u, err := url.Parse(auth.URL)
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		observed = q.Get("code_challenge")
		if observed == "" || q.Has("code_verifier") || q.Has("client_secret") || q.Get("redirect_uri") != redirectURL || q.Get("code_challenge_method") != "S256" || q.Get("response_type") != "code" || q.Get("resource") != serviceURL || q.Get("client_id") != "app" || q.Get("scope") != "read write" || q.Get("state") != auth.State || len(auth.State) < 24 || auth.Issuer != issuerURL || auth.TokenEndpoint != tokenURL {
			t.Fatal("authorization parameters")
		}
		return callback(auth), nil
	})
	if err != nil || !Snapshot(a.Home).Has(a) {
		t.Fatal(err)
	}
	other := a
	other.Scope = ""
	if Snapshot(a.Home).Has(other) {
		t.Fatal("project token leaked")
	}
	info, err := os.Stat(filepath.Join(a.Home, a.file()))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal(err)
	}
	if v, err := a.Token(ctx); err != nil || v != "first" {
		t.Fatal(v, err)
	}
	now = now.Add(2 * time.Minute)
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			if v, err := a.Token(ctx); err != nil || v != "second" {
				t.Error(v, err)
			}
		})
	}
	wg.Wait()
	if tokens.Load() != 2 {
		t.Fatal(tokens.Load())
	}
	for _, want := range []string{"third", "fourth", "fourth"} {
		now = now.Add(time.Hour)
		if v, err := a.Token(ctx); err != nil || v != want {
			t.Fatal(v, err)
		}
	}
	for range 2 {
		if err = a.Logout(ctx); err != nil || Snapshot(a.Home).Has(a) {
			t.Fatal(err)
		}
	}
}

func TestCallbackBinding(t *testing.T) {
	auth := Authorization{Redirect: redirectURL, State: "known", Issuer: issuerURL, requireIssuer: true}
	ok := callback(auth)
	for _, bad := range []string{
		ok + "#", ok + "#fragment", ok + "&state=known", ok + "&code=other", ok + "&error=access_denied", ok + "&iss=other",
		strings.Replace(ok, "127.0.0.1", "localhost", 1), strings.Replace(ok, "/callback", "/else", 1), strings.Replace(ok, "known", "different", 1), strings.Replace(ok, "tenant", "tenant%2F", 1),
		redirectURL + "?state=known&code=x", ":bad", redirectURL + "?state=known&code=&iss=%xx",
	} {
		if _, err := auth.code(bad); !errors.Is(err, ErrCallback) {
			t.Fatal("accepted", bad)
		}
	}
	auth.requireIssuer = false
	if code, err := auth.code(redirectURL + "?state=known&code=yes"); err != nil || code != "yes" {
		t.Fatal(code, err)
	}
}
