package usecase

import (
	"context"
	"crypto/rand"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
)

// PrepareTurn starts the CLI that a turn with these options would use, while
// the user is still typing. It writes nothing and sends no conversation. The
// turn is admitted as usual later, and starts its own CLI if anything differs.
func (s *Service) PrepareTurn(ctx context.Context, c Submit) error {
	if c.Parent != "" || c.Worktree || c.Scratch || c.Plan || c.Temporary || c.ReadOnly {
		return nil
	}
	c.Key, c.Text = rand.Text(), ""
	d := dispatch{receipt: c.receipt()}
	d.settings, _ = s.settings()
	if s.Upstreams != nil {
		d.selectUpstreams = s.Upstreams.Snapshot()
	}
	if err := s.Tx.RunReadOnly(ctx, func(r tx.ReadOnlyTx) error { return s.prepare(ctx, r, c, true, &d) }); err != nil {
		return err
	}
	driver, ok := d.connection.Driver.(agent.Preparer)
	// The user's own MCP servers must not start without an authorized turn.
	if !ok || d.request.Upstreams != nil {
		return nil
	}
	if d.request.Access.Enabled {
		// Placeholder: the turn brings its own grant, and this one is never valid.
		d.request.Grant = agent.Grant{Run: c.Key, Secret: rand.Text()}
	}
	driver.Prepare(d.request)
	return nil
}
