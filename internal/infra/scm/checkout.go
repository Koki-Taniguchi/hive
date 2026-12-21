package scm

import (
	"context"
	"errors"
	"strings"
)

// CheckoutHead reads the worktree at the time of dispatch. A journal branch
// name alone cannot detect a manual checkout or an unpushed local commit.
func (g GitHub) CheckoutHead(ctx context.Context, dir string) (string, string, error) {
	raw, err := g.run(ctx, dir, "git", "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return "", "", err
	}
	branch := strings.TrimSpace(string(raw))
	if branch == "" || branch == "HEAD" {
		return "", "", errors.New("PR repair requires a checked-out branch")
	}
	head, err := g.run(ctx, dir, "git", "rev-parse", "--verify", "HEAD")
	if err != nil {
		return "", "", err
	}
	return branch, strings.TrimSpace(string(head)), nil
}
