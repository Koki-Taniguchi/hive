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
	if len(args) > 0 && (args[0] == "help" || helpFlag(args[0])) {
		_, err := fmt.Fprintln(out, worktreeUsage)
		return err
	}
	if len(args) == 0 || args[0] != "prune" {
		return errors.New(worktreeUsage)
	}
	fs := flag.NewFlagSet("worktree prune", flag.ContinueOnError)
	force := fs.Bool("force", false, "also remove idle child worktrees with uncommitted changes or unmerged commits (keeps those branches)")
	if err := parseFlags(fs, args[1:], out); errors.Is(err, flag.ErrHelp) {
		return err
	} else if err != nil || fs.NArg() > 0 {
		return errors.New(worktreeUsage)
	}
	active := make(map[string]bool)
	// Without the list of running threads, any worktree may be in use.
	db, err := journal.Open(homeDir)
	if err != nil {
		return err
	}
	defer db.Close()
	if err := db.RunReadOnly(ctx, func(r tx.ReadOnlyTx) error {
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
	}); err != nil {
		return err
	}
	pruned, err := (gitwork.Repository{Home: homeDir}).PruneChildWorktrees(ctx, *force, active)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Removed %d stale child worktree(s)\n", pruned.Removed)
	if len(pruned.Unmerged) > 0 {
		fmt.Fprintf(out, "Kept %d branch(es) with unmerged commits:\n", len(pruned.Unmerged))
		for _, branch := range pruned.Unmerged {
			fmt.Fprintf(out, "  %s\n", branch)
		}
		fmt.Fprintln(out, "Merge them, or delete one with git branch -D <name>.")
	}
	return nil
}

// Keep domain import used if needed in future expansions.
var _ = domain.Workspace{}
