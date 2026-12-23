package mcp

import (
	"context"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

type grantedAPI struct{ want agent.Grant }

func (b grantedAPI) ToolAccess(_ context.Context, g agent.Grant) (policy.Tools, error) {
	if g != b.want {
		return policy.Tools{}, errNoTurn
	}
	return policy.Tools{Enabled: true, Threads: true}, nil
}

func (b grantedAPI) CallTool(_ context.Context, g agent.Grant, tool string, _ agent.ToolInput) (any, error) {
	if g != b.want {
		return nil, errNoTurn
	}
	return tool, nil
}

func TestLateToolsNeedATurn(t *testing.T) {
	late := &Late{Access: policy.Tools{Enabled: true}}
	guess, real := agent.Grant{Run: "guess", Secret: "x"}, agent.Grant{Run: "turn", Secret: "y"}
	if got, err := late.ToolAccess(t.Context(), guess); err != nil || got != late.Access {
		t.Fatal(got, err)
	}
	if v, err := late.CallTool(t.Context(), guess, "thread_read", agent.ToolInput{}); err == nil || v != nil {
		t.Fatal("called a tool without a turn")
	}
	late.Bind(Server{API: grantedAPI{real}, Grant: real})
	if got, err := late.ToolAccess(t.Context(), guess); err != nil || !got.Threads {
		t.Fatal(got, err)
	}
	if v, err := late.CallTool(t.Context(), guess, "thread_read", agent.ToolInput{}); err != nil || v != "thread_read" {
		t.Fatal(v, err)
	}
}
