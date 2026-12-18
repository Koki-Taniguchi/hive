package mcpauth

import (
	"context"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/infra/private"
)

type client struct {
	ID       string `json:"client_id"`
	Endpoint string `json:"endpoint"`
	Method   string `json:"method"`
}

type credentials struct {
	Client  client    `json:"client"`
	Access  string    `json:"access_token"`
	Refresh string    `json:"refresh_token,omitempty"`
	Expires time.Time `json:"expires,omitzero"`
}

func (a Account) update(ctx context.Context, change func(private.Document) error) error {
	return (private.Store{Dir: a.Home}).Locked(ctx, a.file(), change)
}
func (a Account) Logout(ctx context.Context) error {
	return a.update(ctx, func(d private.Document) error { return d.Remove() })
}

// Index contains names of credentials, never their contents. Select a
// project from this snapshot without opening files in the journal Tx.
type Index map[string]bool

func Snapshot(home string) Index {
	idx := Index{}
	entries, _ := os.ReadDir(home)
	for _, e := range entries {
		if e.Type().IsRegular() && strings.HasPrefix(e.Name(), "mcp-oauth-") {
			idx[e.Name()] = true
		}
	}
	return idx
}
func (i Index) Has(a Account) bool { return i[a.file()] }

func (a Account) exchange(ctx context.Context, d private.Document, c client, form url.Values) (string, error) {
	req := submission{kind: "application/x-www-form-urlencoded"}
	form.Set("resource", a.Server.Spec.URL)
	switch c.Method {
	case "none":
		form.Set("client_id", c.ID)
	case "client_secret_basic", "client_secret_post":
		if a.Server.ClientSecret == "" {
			return "", ErrLogin
		}
		if c.Method == "client_secret_basic" {
			req.basicID, req.basicSecret = c.ID, a.Server.ClientSecret
		} else {
			form.Set("client_id", c.ID)
			form.Set("client_secret", a.Server.ClientSecret)
		}
	default:
		return "", ErrLogin
	}
	req.data = []byte(form.Encode())
	var reply struct {
		Access   string `json:"access_token"`
		Refresh  string `json:"refresh_token"`
		Type     string `json:"token_type"`
		Lifetime *int64 `json:"expires_in"`
	}
	if a.fetch(ctx, c.Endpoint, &req, &reply) != nil || !strings.EqualFold(reply.Type, "Bearer") || !validAccess(reply.Access) || reply.Refresh != "" && !clean(reply.Refresh) {
		return "", ErrToken
	}
	v := credentials{Client: c, Access: reply.Access, Refresh: reply.Refresh}
	if v.Refresh == "" {
		v.Refresh = form.Get("refresh_token")
	}
	if n := reply.Lifetime; n != nil {
		if *n <= 0 || *n > 10*365*24*3600 {
			return "", ErrToken
		}
		v.Expires = a.now().UTC().Add(time.Duration(*n-min(30, *n/10)) * time.Second)
	}
	if err := d.Write(v); err != nil {
		return "", err
	}
	return v.Access, nil
}

func validAccess(v string) bool { return clean(v) && !strings.Contains(v, " ") }

// Token re-reads the latest rotation under a cross-process lock. No tool
// request is ever retried while refreshing. Missing grants fail closed.
func (a Account) Token(ctx context.Context) (string, error) {
	var token string
	err := a.update(ctx, func(d private.Document) error {
		var saved credentials
		if d.Read(&saved) != nil || !validAccess(saved.Access) || !clean(saved.Client.ID) {
			return ErrLogin
		}
		if saved.Expires.IsZero() || a.now().Before(saved.Expires) {
			token = saved.Access
			return nil
		}
		if !clean(saved.Refresh) {
			return ErrLogin
		}
		var err error
		token, err = a.exchange(ctx, d, saved.Client, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {saved.Refresh}})
		return err
	})
	return token, err
}
