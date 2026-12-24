package mcpauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"unicode"

	"github.com/Koki-Taniguchi/hive/internal/infra/private"
)

type Authorization struct {
	URL, Redirect, Issuer, TokenEndpoint, State string
	requireIssuer                               bool
}

const googleIssuer = "https://accounts.google.com"

type Consent func(context.Context, Authorization) (string, error)

func (v Authorization) Matches(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Fragment != "" || strings.Contains(raw, "#") || len(raw) > 16384 {
		return false
	}
	attrs, err := url.ParseQuery(u.RawQuery)
	u.RawQuery = ""
	return err == nil && u.String() == v.Redirect && v.State != "" && len(attrs["state"]) == 1 && subtle.ConstantTimeCompare([]byte(attrs.Get("state")), []byte(v.State)) == 1
}

func (v Authorization) code(raw string) (string, error) {
	if !v.Matches(raw) {
		return "", ErrCallback
	}
	u, _ := url.Parse(raw)
	q := u.Query()
	if q.Has("error") || len(q["code"]) != 1 || !clean(q.Get("code")) {
		return "", ErrCallback
	}
	if v.requireIssuer || q.Has("iss") {
		if len(q["iss"]) != 1 || q.Get("iss") != v.Issuer {
			return "", ErrCallback
		}
	}
	return q.Get("code"), nil
}

func clean(s string) bool {
	return len(s) > 0 && len(s) <= 16<<10 && strings.IndexFunc(s, unicode.IsControl) < 0
}

func (a Account) register(ctx context.Context, m metadata, redirect string) (client, error) {
	o := a.Server.Spec.OAuth
	c := client{ID: o.ClientID, Endpoint: m.Token, Method: "none"}
	if c.ID != "" {
		if a.Server.ClientSecret != "" {
			c.Method = "client_secret_basic"
			if !slices.Contains(m.Methods, c.Method) && slices.Contains(m.Methods, "client_secret_post") {
				c.Method = "client_secret_post"
			}
		}
		if len(m.Methods) > 0 && !slices.Contains(m.Methods, c.Method) {
			return client{}, ErrRegistration
		}
		return c, nil
	}
	if m.Register == "" {
		return client{}, ErrRegistration
	}
	data, _ := json.Marshal(map[string]any{
		"client_name": "hive", "redirect_uris": []string{redirect},
		"response_types": []string{"code"}, "grant_types": []string{"authorization_code", "refresh_token"},
		"token_endpoint_auth_method": "none",
	})
	var result struct {
		ID        string   `json:"client_id"`
		Method    string   `json:"token_endpoint_auth_method"`
		Redirects []string `json:"redirect_uris"`
	}
	if a.fetch(ctx, m.Register, &submission{kind: "application/json", data: data}, &result) != nil || !clean(result.ID) || result.Method != "" && result.Method != "none" || len(result.Redirects) != 0 && !slices.Contains(result.Redirects, redirect) {
		return client{}, ErrRegistration
	}
	c.ID = result.ID
	return c, nil
}

// Login never holds the token lock while the user is authorizing access.
// State and the untransmitted verifier live only for this invocation.
func (a Account) Login(ctx context.Context, redirect string, consent Consent) error {
	callback, err := url.Parse(redirect)
	if err != nil || callback.Scheme != "http" || callback.Hostname() != "127.0.0.1" || callback.Port() == "" || callback.User != nil || callback.RawQuery != "" || callback.ForceQuery || callback.Fragment != "" || consent == nil {
		return ErrCallback
	}
	m, scopes, err := a.discover(ctx)
	if err != nil {
		return err
	}
	c, err := a.register(ctx, m, redirect)
	if err != nil {
		return err
	}
	var seed [48]byte
	rand.Read(seed[:])
	verifier := base64.RawURLEncoding.EncodeToString(seed[:])
	digest := sha256.Sum256([]byte(verifier))
	state := rand.Text()
	q := url.Values{
		"response_type": {"code"}, "client_id": {c.ID}, "redirect_uri": {redirect},
		"resource": {a.Server.Spec.URL}, "state": {state},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(digest[:])}, "code_challenge_method": {"S256"},
	}
	if len(scopes) > 0 {
		q.Set("scope", strings.Join(scopes, " "))
	}
	if m.Issuer == googleIssuer {
		// Google omits the refresh token otherwise, and access ends in an hour.
		q.Set("access_type", "offline")
		q.Set("prompt", "consent")
	}
	request := Authorization{URL: m.Authorization + "?" + q.Encode(), Redirect: redirect, Issuer: m.Issuer, State: state, TokenEndpoint: m.Token, requireIssuer: m.ResponseIssuer}
	raw, err := consent(ctx, request)
	if err != nil {
		return err
	}
	code, err := request.code(raw)
	if err != nil {
		return err
	}
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "code_verifier": {verifier}, "redirect_uri": {redirect}}
	return a.update(ctx, func(doc private.Document) error {
		_, err := a.exchange(ctx, doc, c, form)
		return err
	})
}
