package provider

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

const (
	claudeStatusID = "mcp-status"
	claudeProxy    = "claudeai-proxy"
	// The names of all tools of claude.ai connectors start with this.
	claudeConnectorTool = "mcp__claude_ai_"
	codexAppServer      = "codex_apps"
	statusInterval      = 200 * time.Millisecond
	// Claude connects in the background, in about one second. A connector that
	// was removed from the account never appears, so do not wait forever.
	connectorWait = 8 * time.Second
	maxConnectors = 256
)

var errConnectors = errors.New("unexpected connector list from provider")

type claudeServer struct {
	Name, Status, Scope string
	Config              struct{ Type, URL string }
	Tools               []struct {
		Name        string
		Annotations struct{ ReadOnly bool }
	}
}

// claudeToolName is how Claude names a tool of an MCP server.
func claudeToolName(server, tool string) string {
	safe := func(r rune) rune {
		if r == '-' || r >= '0' && r <= '9' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' {
			return r
		}
		return '_'
	}
	return "mcp__" + strings.Map(safe, server) + "__" + strings.Map(safe, tool)
}

func claudeServers(raw json.RawMessage) ([]claudeServer, error) {
	var data struct{ McpServers *[]claudeServer }
	if decode(raw, &data) != nil || data.McpServers == nil || len(*data.McpServers) > maxConnectors {
		return nil, errConnectors
	}
	return *data.McpServers, nil
}

// claudeServerRules admits hive's own commands and the chosen addresses. With
// these rules, Claude matches commands and addresses exactly, not by name, so a
// project cannot bring in a server under a known name.
func claudeServerRules(r agent.Request) []object {
	rules := []object{}
	if r.Servers != nil {
		for _, name := range slices.Sorted(maps.Keys(r.Servers.Servers)) {
			s := r.Servers.Servers[name]
			rules = append(rules, object{"serverCommand": append([]string{s.Command}, s.Args...)})
		}
	}
	for _, c := range r.Connectors {
		rules = append(rules, object{"serverUrl": c.ID})
	}
	return rules
}

// awaitConnectors waits until Claude has connected the chosen connectors. The
// first message would otherwise not see their tools. It also refuses to go on if
// Claude loaded a server that hive did not offer.
func (t *claudeTurn) awaitConnectors() error {
	deadline := time.Now().Add(connectorWait)
	for {
		t.servers = nil
		if err := t.w.Send(object{"type": "control_request", "request_id": claudeStatusID, "request": object{"subtype": "mcp_status"}}); err != nil {
			return err
		}
		for t.servers == nil {
			if _, err := t.next(); err != nil {
				return err
			}
		}
		servers, err := claudeServers(t.servers)
		if err != nil {
			return err
		}
		waiting := map[string]bool{}
		t.readOnly = map[string]bool{}
		for _, c := range t.req.Connectors {
			waiting[c.ID] = true
		}
		for _, s := range servers {
			if !t.offered(s) {
				return errors.New("claude loaded an MCP server that hive did not allow, refusing to send")
			}
			if s.Status != "pending" {
				delete(waiting, s.Config.URL)
			}
			for _, tool := range s.Tools {
				if name := claudeToolName(s.Name, tool.Name); tool.Annotations.ReadOnly && strings.HasPrefix(name, claudeConnectorTool) {
					t.readOnly[name] = true
				}
			}
		}
		if len(waiting) == 0 || time.Now().After(deadline) {
			return nil
		}
		time.Sleep(statusInterval)
	}
}

func (t *claudeTurn) offered(s claudeServer) bool {
	if t.req.Servers != nil {
		if _, ok := t.req.Servers.Servers[s.Name]; ok {
			return true
		}
	}
	return slices.ContainsFunc(t.req.Connectors, func(c agent.Connector) bool { return c.ID == s.Config.URL })
}

type codexApp struct {
	Tools, Links map[string]json.RawMessage
}

// codexApps turns on the chosen apps only. An app that the user's own settings
// turn on by name stays on unless it is turned off by name. Tools that do not
// declare themselves read-only ask first, even if those settings approve them.
func codexApps(own map[string]codexApp, r agent.Request) object {
	apps := object{}
	for id := range own {
		apps[id] = object{"enabled": false}
	}
	apps["_default"] = object{"enabled": false}
	const reviewer = "user" // never an automatic review
	for _, c := range r.Connectors {
		app := object{"enabled": true, "default_tools_approval_mode": "writes", "approvals_reviewer": reviewer}
		tools, links := object{}, object{}
		for name := range own[c.ID].Tools {
			tools[name] = object{"approval_mode": "writes", "approvals_reviewer": reviewer}
		}
		for id := range own[c.ID].Links {
			links[id] = object{"default_tools_approval_mode": "writes", "approvals_reviewer": reviewer}
		}
		if len(tools) > 0 {
			app["tools"] = tools
		}
		if len(links) > 0 {
			app["links"] = links
		}
		apps[c.ID] = app
	}
	return apps
}

type codexInstalled struct {
	Apps modelRows[struct {
		ID, RuntimeName string
		Enabled         bool
	}]
}

func checkCodexApps(c *rpc, thread string, chosen []agent.Connector) error {
	if len(chosen) == 0 {
		return nil
	}
	var list codexInstalled
	if err := c.call("app/installed", object{"threadId": thread}, &list); err != nil {
		return err
	}
	for _, app := range list.Apps {
		if app.Enabled && !slices.ContainsFunc(chosen, func(c agent.Connector) bool { return c.ID == app.ID }) {
			return errors.New("codex turned on an app that hive did not allow, refusing to send")
		}
	}
	return nil
}

// readConnectors lists what the user connected to the CLI's own account. It
// sends no message, calls no tool and starts none of the user's local servers.
func (a adapter) readConnectors(ctx context.Context) ([]agent.Connector, error) {
	cfg, err := a.probeLaunch()
	if err != nil {
		return nil, err
	}
	read := codexConnectors
	// Any connector at all, for the arguments only.
	every := agent.Request{Ephemeral: true, Connectors: []agent.Connector{{ID: "https://*"}}}
	if a.binary == "claude" {
		read = claudeConnectors
		cfg.Args = append(claudeArgs(every), "--setting-sources", "")
		cfg.Env = claudeTemporaryEnv(slices.Clone(a.env))
	} else {
		cfg.Args = codexArgs(every)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var out []agent.Connector
	err = a.transport.Exchange(ctx, cfg, func(w Wire) error {
		var e error
		out, e = read(w)
		return e
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(out, func(a, b agent.Connector) int {
		return cmp.Or(strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), strings.Compare(a.ID, b.ID))
	})
	return out, nil
}

func claudeConnectors(w Wire) ([]agent.Connector, error) {
	usage := new(agent.Usage)
	if _, err := claudeProbe(w, "init", "initialize", usage); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(connectorWait)
	for {
		m, err := claudeProbe(w, claudeStatusID, "mcp_status", usage)
		if err != nil {
			return nil, err
		}
		servers, err := claudeServers(m.Response.Payload)
		if err != nil {
			return nil, err
		}
		var out []agent.Connector
		pending := false
		for _, s := range servers {
			// An address with a wildcard would allow more than this connector.
			if s.Config.Type != claudeProxy || !strings.HasPrefix(s.Config.URL, "https://") || strings.Contains(s.Config.URL, "*") {
				continue
			}
			pending = pending || s.Status == "pending"
			out = append(out, agent.Connector{ID: s.Config.URL, Name: strings.TrimPrefix(s.Name, "claude.ai "), NeedsAuth: s.Status == "needs-auth"})
		}
		if len(out) > 0 && !pending || time.Now().After(deadline) {
			return out, nil
		}
		time.Sleep(statusInterval)
	}
}

func codexConnectors(w Wire) ([]agent.Connector, error) {
	c := rpc{w: w}
	if err := initializeCodex(&c, false); err != nil {
		return nil, err
	}
	var list codexInstalled
	if err := c.call("app/installed", object{}, &list); err != nil {
		return nil, err
	}
	var out []agent.Connector
	for _, app := range list.Apps {
		if app.ID == "" || app.ID == "_default" {
			return nil, errConnectors
		}
		out = append(out, agent.Connector{ID: app.ID, Name: cmp.Or(app.RuntimeName, app.ID)})
	}
	return out, nil
}
