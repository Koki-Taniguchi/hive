package provider

import (
	"bytes"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

// codexExtensions lists the features that bring in other tools and skills.
// Hooks are the user's own checks, so only read-only runs turn them off.
func codexExtensions(r agent.Request) []string {
	keys := []string{"plugins", "apps", "skill_mcp_dependency_install"}
	if len(r.Connectors) > 0 {
		keys = []string{"plugins", "skill_mcp_dependency_install"}
	}
	if r.Plan || r.ReadOnly {
		keys = append(keys, "hooks")
	}
	return keys
}

// codexOwnTools leaves only the MCP servers that hive provides. TOML layers
// merge individual MCP entries, so an empty mcp_servers table does not turn off
// inherited servers. Disable them by name on this thread, without echoing their
// launch details or changing the user's profile. The second result leads from
// the names of hive's servers in Codex to those in hive.
func codexOwnTools(c *rpc, r agent.Request) (object, map[string]string, error) {
	var current struct {
		Config struct {
			Features map[string]*bool
			Servers  map[string]struct{ URL *string } `json:"mcp_servers"`
			Apps     map[string]codexApp
		}
	}
	if err := c.call("config/read", object{"cwd": r.Dir, "includeLayers": false}, &current); err != nil {
		return nil, nil, err
	}
	for _, key := range codexExtensions(r) {
		if set := current.Config.Features[key]; set == nil || *set {
			return nil, nil, errors.New("codex did not disable its own extensions")
		}
	}
	if current.Config.Servers == nil {
		return nil, nil, errors.New("codex did not report its MCP configuration")
	}
	servers, names := object{}, map[string]string{}
	for name := range current.Config.Servers {
		servers[name] = object{"enabled": false}
	}
	if r.Servers != nil {
		for _, name := range slices.Sorted(maps.Keys(r.Servers.Servers)) {
			as, server := name, r.Servers.Servers[name]
			if current.Config.Servers[name].URL != nil {
				// Codex merges both entries and rejects a command next to a link.
				for used := true; used; {
					as = "hive-" + as
					_, listed := servers[as]
					_, ours := r.Servers.Servers[as]
					used = listed || ours
				}
			}
			names[as] = name
			own := object{"enabled": true, "command": server.Command, "args": server.Args}
			if name == "hive" {
				// Otherwise the model has to search for each tool before a call.
				// Codex ignores this on its command line.
				own["omit_tools_from"] = []string{"deferred"}
			}
			servers[as] = own
		}
	}
	config := object{"mcp_servers": servers}
	if len(r.Connectors) > 0 {
		config["apps"] = codexApps(current.Config.Apps, r)
	}
	return config, names, nil
}

type codexPreset struct {
	Mode   string
	Name   string
	Effort *string `json:"reasoning_effort"`
}

func planPreset(c *rpc) (*codexPreset, error) {
	var list struct{ Data []codexPreset }
	if err := c.call("collaborationMode/list", object{}, &list); err != nil {
		return nil, err
	}
	for _, v := range list.Data {
		if v.Mode == "plan" && strings.TrimSpace(v.Name) != "" && (v.Effort == nil || strings.TrimSpace(*v.Effort) != "") {
			return &v, nil
		}
	}
	return nil, errors.New("codex does not advertise plan mode")
}

// The final plan item is authoritative. The server's provisional plan
// deltas may be revised, so only publish the completed proposal.
func (s *codexTurn) proposal(item codexItem) error {
	if item.ID == "" || strings.TrimSpace(item.Text) == "" || s.streamed[item.ID] {
		return nil
	}
	s.streamed[item.ID] = true
	if !bytes.HasSuffix(s.out.body.Bytes(), []byte(item.Text)) {
		text := item.Text
		if s.out.body.Len() != 0 {
			text = "\n\n" + text
		}
		if err := appendText(s.out, s.hooks, text); err != nil {
			return err
		}
	}
	s.out.final(item.Text)
	return nil
}
