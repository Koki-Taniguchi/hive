package mcp

import (
	"context"
	"errors"
	"sync/atomic"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

var errNoTurn = errors.New("no turn is running")

// Late serves a CLI that starts before its turn exists. It lists the tools
// that Access allows, and refuses every call until Bind provides the grant.
type Late struct {
	Access policy.Tools
	bound  atomic.Pointer[Server]
}

func (l *Late) Bind(s Server) { l.bound.Store(&s) }

func (l *Late) ToolAccess(ctx context.Context, _ agent.Grant) (policy.Tools, error) {
	if s := l.bound.Load(); s != nil {
		return s.API.ToolAccess(ctx, s.Grant)
	}
	return l.Access, nil
}

func (l *Late) CallTool(ctx context.Context, _ agent.Grant, tool string, in agent.ToolInput) (any, error) {
	if s := l.bound.Load(); s != nil {
		return s.API.CallTool(ctx, s.Grant, tool, in)
	}
	return nil, errNoTurn
}
