package mcpauth

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
)

func TestDiscoveryBoundaries(t *testing.T) {
	for _, bad := range []string{"http://public.invalid", "https://u:p@id.invalid", "https://localhost", "https://loop.localhost", "https://host.local", "https://metadata", "https://127.0.0.1", "https://192.168.3.11", "https://[::1]", "https://100.64.120.3", "file:///etc/passwd"} {
		if _, err := location(bad, serviceURL); err == nil {
			t.Fatal(bad)
		}
	}
	const local = "http://127.0.0.1:8151"
	if ok, err := location(local+"/meta", local); err != nil || !ok {
		t.Fatal(ok, err)
	}
	for _, ip := range []string{"localhost:80", "[::1]:8080", "127.0.0.8:405", "[::ffff:127.0.0.1]:80", "100.64.0.2:80", "198.18.0.3:443", "0.1.1.1:80", "255.255.255.255:80", "169.254.169.254:80", "10.0.0.1:443", "[fc00::1]:443", "[fe80::1]:443"} {
		if safeDial(false, ip) == nil {
			t.Fatal(ip)
		}
	}
	if safeDial(false, "8.8.8.8:443") != nil || safeDial(true, "127.0.0.1:88") != nil || safeDial(true, "8.8.8.8:443") == nil {
		t.Fatal("dial restrictions")
	}
	a := account(t)
	c := a.client(false)
	if c.CheckRedirect(nil, nil) != http.ErrUseLastResponse || c.Transport.(*http.Transport).Proxy != nil {
		t.Fatal("implicit redirect or proxy")
	}
	if _, err := c.Transport.(*http.Transport).DialContext(t.Context(), "tcp", "127.0.0.1:443"); err == nil {
		t.Fatal("resolved private address")
	}
	if name, scopes := challenge([]string{`Bearer realm="unavailable"`}); name != "" || len(scopes) != 0 {
		t.Fatal(name, scopes)
	}
	if name, scopes := challenge(nil); name != "" || len(scopes) != 0 {
		t.Fatal(name, scopes)
	}
	if a.now().IsZero() {
		t.Fatal("clock")
	}
}
func TestFallbackAndUntrustedMetadata(t *testing.T) {
	a := account(t)
	ctx := t.Context()
	if got := wellKnown("https://id.invalid", "oauth-authorization-server"); !slices.Equal(got, []string{"https://id.invalid/.well-known/oauth-authorization-server", "https://id.invalid/.well-known/openid-configuration"}) {
		t.Fatal(got)
	}
	for _, mode := range []string{"missing", "invalid", "ssrf", "scope", "unsupported", "issuer", "endpoint", "oidc", "custom", "auth-missing", "redirect", "oversized", "register", "denied", "wrong-redirect"} {
		t.Run(mode, func(t *testing.T) {
			current := a
			if mode == "invalid" {
				current.Name = "hive"
			}
			if mode == "custom" {
				scoped := *a.Server.Spec.OAuth
				scoped.Scopes = []string{"custom"}
				current.Server.Spec.OAuth = &scoped
			}
			current.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
				switch req.URL.String() {
				case serviceURL:
					if mode == "missing" {
						return nil, io.EOF
					}
					r := response(401, nil)
					if mode == "redirect" {
						r.Header.Set("WWW-Authenticate", `Bearer resource_metadata="http://127.0.0.1:8081/"`)
					}
					return r, nil
				case metadataURL:
					return response(404, nil), nil
				case "https://tools.invalid/.well-known/oauth-protected-resource":
					p := protected{Resource: serviceURL, Issuers: []string{issuerURL}, Scopes: []string{"default"}}
					switch mode {
					case "missing":
						p.Resource = "wrong"
					case "ssrf":
						p.Issuers = []string{"https://127.0.0.1"}
					case "scope":
						p.Scopes = []string{"bad scope"}
					case "oversized":
						return response(200, strings.Repeat("x", maxResponse+1)), nil
					}
					return response(200, p), nil
				case asURL, "https://id.invalid/.well-known/openid-configuration/tenant":
					return response(404, nil), nil
				case issuerURL + "/.well-known/openid-configuration":
					m := serverMetadata()
					switch mode {
					case "auth-missing":
						return response(404, nil), nil
					case "unsupported":
						m.PKCE = []string{"plain"}
					case "issuer":
						m.Issuer += "/"
					case "endpoint":
						m.Token = "http://internal.invalid/token"
					case "register":
						m.Register = ""
					}
					return response(200, m), nil
				case registerURL:
					return response(200, map[string]string{"client_id": "app"}), nil
				default:
					t.Error("unexpected URL", req.URL.String())
					return nil, io.EOF
				}
			})
			if mode == "oidc" || mode == "custom" {
				_, scopes, err := current.discover(ctx)
				want := "default"
				if mode == "custom" {
					want = mode
				}
				if err != nil || !slices.Equal(scopes, []string{want}) {
					t.Fatal(err, scopes)
				}
				return
			}
			err := current.Login(ctx, redirectURL, func(_ context.Context, auth Authorization) (string, error) {
				if mode == "denied" {
					return "", io.EOF
				}
				if mode != "wrong-redirect" {
					t.Error("unexpected consent")
				}
				return redirectURL + "?code=wrong", nil
			})
			want := ErrMetadata
			switch mode {
			case "register":
				want = ErrRegistration
			case "denied":
				want = io.EOF
			case "wrong-redirect":
				want = ErrCallback
			}
			if !errors.Is(err, want) {
				t.Fatal(err, want)
			}
		})
	}
	if err := a.Login(ctx, "https://some.invalid", nil); !errors.Is(err, ErrCallback) {
		t.Fatal(err)
	}
}

func TestIssuerRootSlash(t *testing.T) {
	for _, v := range []struct {
		a, b string
		same bool
	}{
		{googleIssuer, googleIssuer + "/", true}, {googleIssuer, googleIssuer, true},
		{issuerURL, issuerURL + "/", false}, {googleIssuer, googleIssuer + "//", false}, {googleIssuer, "https://accounts.google.com.evil/", false},
	} {
		if sameIssuer(v.a, v.b) != v.same || sameIssuer(v.b, v.a) != v.same {
			t.Error(v)
		}
	}
}

// Google advertises its issuer with a slash and only sends a refresh token on request.
func TestGoogleSignInAsksForOfflineAccess(t *testing.T) {
	for _, issuer := range []string{googleIssuer, "https://id.example"} {
		a := account(t)
		a.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
			switch req.URL.String() {
			case serviceURL:
				return response(200, nil), nil
			case metadataURL:
				return response(200, protected{Resource: serviceURL, Issuers: []string{issuer + "/"}}), nil
			case issuer + "/.well-known/oauth-authorization-server":
				m := serverMetadata()
				m.Issuer = issuer
				return response(200, m), nil
			case registerURL:
				return response(200, map[string]string{"client_id": "app"}), nil
			}
			return response(404, nil), nil
		})
		asked := false
		_ = a.Login(t.Context(), redirectURL, func(_ context.Context, auth Authorization) (string, error) {
			asked = true
			u, _ := url.Parse(auth.URL)
			google := issuer == googleIssuer
			if q := u.Query(); (q.Get("access_type") == "offline") != google || (q.Get("prompt") == "consent") != google || auth.Issuer != issuer {
				t.Error(auth.URL)
			}
			return "", io.EOF
		})
		if !asked {
			t.Fatal("no consent for", issuer)
		}
	}
}
