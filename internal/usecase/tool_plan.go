package usecase

import (
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

// Only access is part of the durable context. The server functions stay
// in memory for this one invocation.
type toolPlan struct {
	access     policy.Tools
	upstreams  *agent.Upstreams
	connectors map[string][]agent.Connector
	warning    string
}

// The selector reads an immutable snapshot. Planning may expose read-only
// local tools, but cannot start external programs or another CLI.
func (c Submit) selectTools(thread domain.Thread, auto uint64, plan bool, selectServers agent.SelectUpstreams) toolPlan {
	var result toolPlan
	if c.Temporary {
		return result
	}
	tools := &result.access
	if auto != 0 || c.MCP {
		tools.Enabled = true
		tools.Project = auto != 0 || c.IncludeMemory
		tools.Global = c.IncludeGlobal
		tools.Threads = c.ReadThreads
		tools.AutoSince = auto
		tools.Write = !plan && (auto != 0 || c.WriteMemory)
	}
	if plan {
		return result
	}
	if c.Delegate {
		var targets string
		if !c.RanShell { // "@" belongs to the command there
			targets = agent.Targets(c.Text)
		}
		if c.DelegateTargets != "" {
			if targets != "" {
				targets += "," + c.DelegateTargets
			} else {
				targets = c.DelegateTargets
			}
		}
		tools.Targets = targets
		if tools.Targets != "" {
			tools.Enabled = true
			tools.AutoDelegate = c.AutoDelegate
		}
	}
	if selectServers == nil {
		return result
	}
	servers := selectServers(thread.Project, thread.Dir())
	if servers == nil {
		return result
	}
	result.warning = servers.Warning
	result.connectors = servers.Connectors
	if len(servers.Servers) > 0 && servers.Identity != "" {
		result.upstreams = servers
		tools.Enabled = true
		tools.UpstreamID = servers.Identity
	}
	return result
}
