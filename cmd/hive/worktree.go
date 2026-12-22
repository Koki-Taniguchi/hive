package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/infra/gitwork"
	"github.com/Koki-Taniguchi/hive/internal/infra/journal"
)

const worktreeUsage = "usage: hive worktree prune [--force]"

func manageWorktrees(ctx context.Context, homeDir string, args []string, out io.Writer) error {
	if len(args) == 0 || args[0] != "prune" {
		return errors.New(worktreeUsage)
	}
	fs := flag.NewFlagSet("worktree prune", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	force := fs.Bool("force", false, "also remove idle child worktrees with uncommitted changes")
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() > 0 {
		return errors.New(worktreeUsage)
	}
	active := make(map[string]bool)
	if db, err := journal.Open(homeDir); err == nil {
		defer db.Close()
		_ = db.RunReadOnly(ctx, func(r tx.ReadOnlyTx) error {
			threads, err := db.Threads(ctx, r)
			if err != nil {
				return err
			}
			for _, t := range threads {
				if t.Active != "" && t.ID != "" {
					active[t.ID] = true
				}
			}
			return nil
		})
	}
	removed, err := (gitwork.Repository{Home: homeDir}).PruneChildWorktrees(ctx, *force, active)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Removed %d stale child worktree(s)\n", removed)
	return nil
}

// Keep domain import used if needed in future expansions.
var _ = domain.Workspace{}
