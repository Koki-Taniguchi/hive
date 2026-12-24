package mcpauth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/mcpconfig"
)

type Account struct {
	Home, Scope, Name string
	Server            mcpconfig.Resolved
	Transport         http.RoundTripper
	Now               func() time.Time
}

func (a Account) file() string {
	key := sha256.Sum256([]byte(a.Scope + "\x00" + a.Server.Spec.ID(a.Name)))
	return "mcp-oauth-" + hex.EncodeToString(key[:]) + ".json"
}

func (a Account) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

type protected struct {
	Resource string   `json:"resource"`
	Issuers  []string `json:"authorization_servers"`
	Scopes   []string `json:"scopes_supported"`
}

type metadata struct {
	Issuer         string   `json:"issuer"`
	Authorization  string   `json:"authorization_endpoint"`
	Token          string   `json:"token_endpoint"`
	Register       string   `json:"registration_endpoint"`
	PKCE           []string `json:"code_challenge_methods_supported"`
	Methods        []string `json:"token_endpoint_auth_methods_supported"`
	ResponseIssuer bool     `json:"authorization_response_iss_parameter_supported"`
}

func wellKnown(issuer string, category string) []string {
	u, _ := url.Parse(issuer)
	base := u.Scheme + "://" + u.Host
	path := strings.TrimSuffix(u.EscapedPath(), "/")
	prefix := base + "/.well-known/"
	out := []string{prefix + category + path}
	if category == "oauth-protected-resource" {
		if path != "" {
			out = append(out, prefix+category)
		}
	} else {
		out = append(out, prefix+"openid-configuration"+path)
		if path != "" {
			out = append(out, base+path+"/.well-known/openid-configuration")
		}
	}
	return out
}

var challengeField = regexp.MustCompile(`(?i)(?:^|,)\s*(resource_metadata|scope)\s*=\s*"([^"\r\n]+)"(?:\s*(?:,|$))`)

func challenge(values []string) (string, []string) {
	for _, value := range values {
		scheme, rest, ok := strings.Cut(strings.TrimSpace(value), " ")
		if !ok || !strings.EqualFold(scheme, "bearer") {
			continue
		}
		var metadataURL string
		var scopes []string
		for len(rest) > 0 {
			m := challengeField.FindStringSubmatchIndex(rest)
			if m == nil {
				break
			}
			value := rest[m[4]:m[5]]
			if strings.EqualFold(rest[m[2]:m[3]], "scope") {
				scopes = strings.Fields(value)
			} else {
				metadataURL = value
			}
			rest = rest[m[1]:]
		}
		return metadataURL, scopes
	}
	return "", nil
}

// An empty path and "/" name the same server. Google advertises one and
// identifies itself with the other. Any other difference is another issuer.
func sameIssuer(a, b string) bool {
	root := func(issuer string) string {
		if u, err := url.Parse(issuer); err == nil && u.Path == "/" {
			return strings.TrimSuffix(issuer, "/")
		}
		return issuer
	}
	return root(a) == root(b)
}

// Discovery never sends a tool invocation or a saved bearer token.
func (a Account) discover(ctx context.Context) (metadata, []string, error) {
	spec := a.Server.Spec
	if spec.OAuth == nil || spec.Validate() != nil || !spec.Active() || !mcpconfig.ValidName(a.Name) {
		return metadata{}, nil, ErrMetadata
	}
	locations := wellKnown(spec.URL, "oauth-protected-resource")
	var scopes []string
	if res, err := a.send(ctx, spec.URL, nil); err == nil {
		res.Body.Close()
		if res.StatusCode == http.StatusUnauthorized {
			var advertised string
			advertised, scopes = challenge(res.Header.Values("WWW-Authenticate"))
			if advertised != "" {
				locations = []string{advertised}
			}
		}
	}
	var resource protected
	for _, location := range locations {
		resource = protected{}
		if a.fetch(ctx, location, nil, &resource) == nil {
			break
		}
		resource = protected{}
	}
	if resource.Resource != spec.URL || len(resource.Issuers) == 0 {
		return metadata{}, nil, ErrMetadata
	}
	issuer := resource.Issuers[0]
	if _, err := location(issuer, spec.URL); err != nil {
		return metadata{}, nil, ErrMetadata
	}
	if len(scopes) == 0 {
		scopes = resource.Scopes
	}
	if len(spec.OAuth.Scopes) > 0 {
		scopes = spec.OAuth.Scopes
	}
	if (mcpconfig.Server{URL: spec.URL, OAuth: &mcpconfig.OAuth{Scopes: scopes}}).Validate() != nil {
		return metadata{}, nil, ErrMetadata
	}
	for _, address := range wellKnown(issuer, "oauth-authorization-server") {
		var m metadata
		if a.fetch(ctx, address, nil, &m) != nil {
			continue
		}
		if !sameIssuer(m.Issuer, issuer) || !slices.Contains(m.PKCE, "S256") {
			return metadata{}, nil, ErrMetadata
		}
		for _, endpoint := range []string{m.Authorization, m.Token} {
			if _, err := location(endpoint, spec.URL); err != nil {
				return metadata{}, nil, ErrMetadata
			}
		}
		return m, scopes, nil
	}
	return metadata{}, nil, ErrMetadata
}
