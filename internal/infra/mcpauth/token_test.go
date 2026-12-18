package mcpauth

import (
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/infra/private"
)

func TestClientCredentialsNeverPersist(t *testing.T) {
	ctx := t.Context()
	for _, method := range []string{"client_secret_basic", "client_secret_post", "none"} {
		a := account(t)
		a.Server.Spec.OAuth.ClientID = "app 1"
		if method != "none" {
			a.Server.ClientSecret = "fixed+proof"
		}
		m := serverMetadata()
		m.Methods = []string{method}
		c, err := a.register(ctx, m, redirectURL)
		if err != nil || c.Method != method {
			t.Fatal(c, err)
		}
		a.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
			if req.ParseForm() != nil {
				t.Error("invalid post")
			}
			user, pass, basic := req.BasicAuth()
			switch method {
			case "client_secret_basic":
				if !basic || user != "app+1" || pass != "fixed%2Bproof" || req.Form.Has("client_secret") {
					t.Error("incorrect basic auth")
				}
			case "client_secret_post":
				if basic || req.Form.Get("client_secret") != a.Server.ClientSecret || req.Form.Get("client_id") != c.ID {
					t.Error("incorrect form")
				}
			case "none":
				if basic || req.Form.Has("client_secret") {
					t.Error("unexpected credentials")
				}
			}
			return response(200, map[string]any{"access_token": "example", "token_type": "bearer", "expires_in": 120}), nil
		})
		if err := a.update(ctx, func(doc private.Document) error {
			_, err := a.exchange(ctx, doc, c, url.Values{})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(a.Home, a.file()))
		if err != nil || strings.Contains(string(data), "fixed+proof") {
			t.Fatal("secret written to disk", err)
		}
		a.Now = func() time.Time { return time.Now().Add(time.Hour) }
		if _, err = a.Token(ctx); !errors.Is(err, ErrLogin) {
			t.Fatal(err)
		}
		m.Methods = []string{"unexpected"}
		if _, err = a.register(ctx, m, redirectURL); !errors.Is(err, ErrRegistration) {
			t.Fatal(err)
		}
	}
}

func TestTokenFailures(t *testing.T) {
	a := account(t)
	ctx := t.Context()
	a.Transport = roundTrip(func(*http.Request) (*http.Response, error) {
		return response(201, map[string]string{"client_id": "app", "token_endpoint_auth_method": "unexpected"}), nil
	})
	if _, err := a.register(ctx, serverMetadata(), redirectURL); !errors.Is(err, ErrRegistration) {
		t.Fatal(err)
	}
	for _, method := range []string{"client_secret_basic", "client_secret_post", "invalid"} {
		if _, err := a.exchange(ctx, private.Document{}, client{Method: method}, url.Values{}); !errors.Is(err, ErrLogin) {
			t.Fatal(err)
		}
	}
	for _, responseBody := range []map[string]any{
		{"access_token": "bad value", "token_type": "bearer"},
		{"access_token": "access", "token_type": "bearer", "expires_in": -1},
		{"access_token": "access", "token_type": "bearer", "refresh_token": "\n"},
		{"access_token": "access", "token_type": "unsupported"},
	} {
		a.Transport = roundTrip(func(*http.Request) (*http.Response, error) { return response(200, responseBody), nil })
		if _, err := a.exchange(ctx, private.Document{}, client{Method: "none", Endpoint: tokenURL}, url.Values{}); !errors.Is(err, ErrToken) {
			t.Fatal(err)
		}
	}
	a.Transport = roundTrip(func(*http.Request) (*http.Response, error) {
		return response(200, map[string]string{"access_token": "access", "token_type": "bearer"}), nil
	})
	err := a.update(ctx, func(doc private.Document) error {
		if err := os.Mkdir(filepath.Join(a.Home, a.file()), 0700); err != nil {
			t.Fatal(err)
		}
		_, err := a.exchange(ctx, doc, client{Method: "none", Endpoint: tokenURL}, url.Values{})
		return err
	})
	if err == nil {
		t.Fatal("ignored failure to save credentials")
	}
}
