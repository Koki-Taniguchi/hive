// Package upstream owns external MCP settings and connections. All configured
// executable paths come from the user's private hive home, never a checkout.
package upstream

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"slices"

	"github.com/Koki-Taniguchi/hive/internal/infra/mcpauth"
	"github.com/Koki-Taniguchi/hive/internal/infra/private"
	"github.com/Koki-Taniguchi/hive/internal/mcpconfig"
)

const settingsFile = "mcp.json"

type Settings struct{ Home string }

func checked(c mcpconfig.Catalog, err error) (mcpconfig.Catalog, error) {
	if errors.Is(err, fs.ErrNotExist) {
		return mcpconfig.Catalog{}, nil
	}
	if err != nil {
		return mcpconfig.Catalog{}, err
	}
	if err = c.Validate(); err != nil {
		return mcpconfig.Catalog{}, err
	}
	return c, nil
}

func (s Settings) Load() (mcpconfig.Catalog, error) {
	var c mcpconfig.Catalog
	err := (private.Store{Dir: s.Home}).Read(settingsFile, &c)
	return checked(c, err)
}

func (s Settings) Change(ctx context.Context, scope, name, op string, v mcpconfig.Server) error {
	return (private.Store{Dir: s.Home}).Locked(ctx, settingsFile, func(d private.Document) error {
		var c mcpconfig.Catalog
		err := d.Read(&c)
		c, err = checked(c, err)
		if err != nil {
			return err
		}
		prior := c.Effective(scope)[name]
		if err = c.Set(scope, name, op, v); err != nil {
			return err
		}
		if op == "remove" && prior.OAuth != nil {
			if err := (mcpauth.Account{Home: s.Home, Scope: scope, Name: name, Server: mcpconfig.Resolved{Spec: prior}}).Logout(ctx); err != nil {
				return err
			}
		}
		return d.Write(c)
	})
}

// Scope follows the setting that supplied the URL. A local override never
// receives a user-scoped token, even if both endpoints have the same name.
func (s Settings) account(c mcpconfig.Catalog, project, name string, v mcpconfig.Resolved) mcpauth.Account {
	if _, own := c.Projects[project][name]; !own {
		project = ""
	}
	return mcpauth.Account{Home: s.Home, Name: name, Scope: project, Server: v}
}

func (s Settings) Account(project, name string, lookup mcpconfig.Lookup) (mcpauth.Account, error) {
	c, err := s.Load()
	if err != nil {
		return mcpauth.Account{}, err
	}
	spec := c.Effective(project)[name]
	if spec.OAuth == nil {
		return mcpauth.Account{}, errors.New("OAuth-enabled MCP server not found")
	}
	v := mcpconfig.Resolved{Spec: spec}
	// Logout also works after a credential's environment variable was unset.
	if lookup != nil {
		v, err = spec.Resolve(lookup)
		if err != nil {
			return mcpauth.Account{}, err
		}
	}
	return s.account(c, project, name, v), nil
}

// Info excludes command arguments, URLs, client credentials and resolved
// values. This is a configuration check; it never starts a server.
type Info struct {
	Name      string `json:"name"`
	Scope     string `json:"scope"`
	Transport string `json:"transport,omitempty"`
	State     string `json:"state"`
	Problem   string `json:"problem,omitempty"`
}

func (s Settings) List(project string, lookup mcpconfig.Lookup) ([]Info, error) {
	c, err := s.Load()
	if err != nil {
		return nil, err
	}
	servers := c.Effective(project)
	grants := mcpauth.Snapshot(s.Home)
	out := []Info{}
	for _, name := range slices.Sorted(maps.Keys(servers)) {
		v := servers[name]
		info := Info{Name: name, Scope: "user", Transport: v.Transport(), State: "configured"}
		if _, ok := c.Projects[project][name]; ok {
			info.Scope = "project"
		}
		switch {
		case !v.Active():
			info.State = "disabled"
		default:
			if _, err := v.Resolve(lookup); err != nil {
				info.State, info.Problem = "unavailable", err.Error()
			} else if v.OAuth != nil {
				info.State = "login_required"
				if grants.Has(s.account(c, project, name, mcpconfig.Resolved{Spec: v})) {
					info.State = "authorized"
				}
			}
		}
		out = append(out, info)
	}
	return out, nil
}
