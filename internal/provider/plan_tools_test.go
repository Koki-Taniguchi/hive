package provider

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

type planBinder struct {
	servers *agent.ToolSet
	closed  bool
}

func (b *planBinder) Bind(context.Context, agent.Request, string, []string) (*agent.ToolSet, func(), error) {
	return b.servers, func() { b.closed = true }, nil
}

func (b *planBinder) Prepare(context.Context, agent.Request, string, []string) (*agent.ToolSet, func(agent.Request) error, func(), error) {
	panic("prepared a plan")
}

func TestPlanToolConfiguration(t *testing.T) {
	r := request()
	r.Plan = true
	r.Grant = agent.Grant{Run: r.Key, Secret: "local"}
	for _, k := range []string{"codex", "claude"} {
		for _, set := range []*agent.ToolSet{
			nil, {}, {Servers: map[string]agent.ToolCommand{"hive": {}}},
			{Servers: map[string]agent.ToolCommand{"hive": {Command: "x"}, "other": {Command: "unused"}}},
			{Servers: map[string]agent.ToolCommand{"other": {Command: "unused"}}},
		} {
			f := script(planStart + planEnd)
			reg := New(f, nil)
			b := &planBinder{servers: set}
			reg.Tools = b
			conn, _ := reg.Resolve(k, "")
			if _, err := conn.Driver.Run(t.Context(), r, agent.Hooks{}); err == nil || !b.closed || f.calls != 0 {
				t.Fatal(k, set, err)
			}
		}
	}
	f := script(planStart + planEnd)
	reg := New(f, nil)
	box := &toolbox{}
	reg.Tools = box
	conn, _ := reg.Resolve("codex", "")
	if _, err := conn.Driver.Run(t.Context(), r, agent.Hooks{}); err != nil || !box.closed.Load() {
		t.Fatal(err, box)
	}
	checkWire(t, f.sent[4:5], `{"id":4,"method":"thread/start","params":{"config":{"mcp_servers":{"abc":{"enabled":false},"hive":{"enabled":true,"command":"/apps/hi ve","args":["mcp","serve","--session","/a"],"omit_tools_from":["deferred"]}}},"cwd":"/workspace","ephemeral":true,"experimentalRawEvents":true,"approvalPolicy":"on-request","approvalsReviewer":"user","sandbox":"read-only"}}`)
}

func TestNonPlanUpstreamBindings(t *testing.T) {
	f := script(`{"id":1,"result":{}}{"id":2,"result":{"config":{"features":{"plugins":false,"apps":false,"skill_mcp_dependency_install":false},"mcp_servers":{}}}}`)
	reg := New(f, nil)
	b := &planBinder{servers: &agent.ToolSet{Servers: map[string]agent.ToolCommand{"external": {Command: "relay"}}}}
	reg.Tools = b
	c, _ := reg.Resolve("codex", "")
	r := request()
	r.Grant = agent.Grant{Run: r.Key, Secret: "temp"}
	if _, err := c.Driver.Run(t.Context(), r, agent.Hooks{}); !errors.Is(err, io.EOF) || !b.closed || !strings.Contains(string(mustJSON(f.sent)), `"external":{"args":null,"command":"relay","enabled":true}`) {
		t.Fatal(err, b, f.sent)
	}
}
