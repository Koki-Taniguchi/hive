package provider

import (
	"bytes"
	"errors"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

// TOML layers merge individual MCP entries. An empty mcp_servers table
// does not turn off inherited servers. Disable them by name on this thread,
// without echoing their launch details or changing the user's profile.
var planFeatures = []string{"hooks", "plugins", "apps", "skill_mcp_dependency_install"}

func planConfig(c *rpc, r agent.Request) (object, error) {
	var current struct {
		Config struct {
			Features map[string]*bool
			Servers  map[string]struct{} `json:"mcp_servers"`
		}
	}
	if err := c.call("config/read", object{"cwd": r.Dir, "includeLayers": false}, &current); err != nil {
		return nil, err
	}
	for _, key := range planFeatures {
		if set := current.Config.Features[key]; set == nil || *set {
			return nil, errors.New("codex did not disable extensions for a read-only run")
		}
	}
	if current.Config.Servers == nil {
		return nil, errors.New("codex did not report its MCP configuration for a read-only run")
	}
	servers := object{}
	for name := range current.Config.Servers {
		servers[name] = object{"enabled": false}
	}
	// A thread-level mcp_servers table replaces the app-server command
	// line's table. Restore only this turn's own read-only bridge.
	if r.Servers != nil {
		hive := r.Servers.Servers["hive"]
		servers["hive"] = object{"enabled": true, "command": hive.Command, "args": hive.Args}
	}
	return object{"mcp_servers": servers}, nil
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
