// Package gitview selects read-only Git commands. The caller resolves
// revisions against a single checkout and executes the resulting arguments.
package gitview

import (
	"context"
	"encoding/hex"
	"errors"
	"path/filepath"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/domain"
)

// Revisions is scoped to the checkout being inspected. Working-copy and
// checkpoint diffs never need a revision lookup.
type Revisions interface {
	Commit(ctx context.Context, ref string) (string, error)
	MergeBase(ctx context.Context, commit string) (string, error)
}

var (
	errRevision   = errors.New("invalid Git revision")
	errSource     = errors.New("expected working, base, commit or turn")
	errCheckpoint = errors.New("no comparable checkpoints for this turn; check whether HEAD moved")
)

// Stored trees and resolved commits must be full object names. In particular,
// a checkpoint cannot be interpreted as an option or a moving branch name.
func objectID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func compareTurn(id string, turn domain.Turn) ([]string, error) {
	a, b := turn.Before, turn.After
	if id == "" || turn.At.Thread != id || a.Head != b.Head || !objectID(a.Head) ||
		!objectID(a.Tree) || !objectID(b.Tree) || len(a.Tree) != len(a.Head) || len(b.Tree) != len(a.Head) {
		return nil, errCheckpoint
	}
	return []string{a.Tree, b.Tree}, nil
}

func resolve(ctx context.Context, refs Revisions, ref string, base bool) (string, error) {
	if ref == "" || strings.HasPrefix(ref, "-") || strings.ContainsAny(ref, "\n\r\x00") {
		return "", errRevision
	}
	id, err := refs.Commit(ctx, ref)
	if err != nil {
		return "", err
	}
	if !objectID(id) {
		return "", errRevision
	}
	if !base {
		return id, nil
	}
	common, err := refs.MergeBase(ctx, id)
	if err != nil {
		return "", err
	}
	if len(common) != len(id) || !objectID(common) {
		return "", errRevision
	}
	return common, nil
}

func diff(ctx context.Context, refs Revisions, t domain.Thread, turn domain.Turn, q domain.Inspection) ([]string, error) {
	args := []string{"diff", "--no-ext-diff", "--no-textconv", "--no-color"}
	if q.IgnoreSpace {
		args = append(args, "--ignore-all-space")
	}
	switch q.Source {
	case "", "working":
		return append(args, "HEAD"), nil
	case "turn":
		trees, err := compareTurn(t.ID, turn)
		if err != nil {
			return nil, err
		}
		return append(args, trees...), nil
	case "base", "commit":
		ref := q.Revision
		if ref == "" && q.Source == "base" {
			ref = t.Workspace.Base
		}
		id, err := resolve(ctx, refs, ref, q.Source == "base")
		if err != nil {
			return nil, err
		}
		if q.Source == "commit" {
			args[0] = "show"
			args = append(args, "--format=")
		}
		return append(args, id), nil
	default:
		return nil, errSource
	}
}

// Arguments accepts exactly the options supported by the selected view.
// An explicit path separator also disambiguates HEAD from a file named HEAD.
func Arguments(ctx context.Context, refs Revisions, t domain.Thread, turn domain.Turn, q domain.Inspection) ([]string, error) {
	if q.Action != "diff" && (q.Source != "" || q.IgnoreSpace) ||
		q.Revision != "" && q.Source != "base" && q.Source != "commit" {
		return nil, errSource
	}
	if q.Path != "" && (q.Action != "diff" && q.Action != "status" || !filepath.IsLocal(q.Path)) {
		return nil, errors.New("expected a relative workspace file")
	}
	var args []string
	switch q.Action {
	case "worktrees":
		return []string{"worktree", "list", "--porcelain"}, nil
	case "branches":
		return []string{"branch", "--list", "--all", "--no-color"}, nil
	case "commits":
		return []string{"log", "--max-count=100", "--format=%H %s"}, nil
	case "status":
		args = []string{"status", "--short", "--branch"}
	case "diff":
		var err error
		args, err = diff(ctx, refs, t, turn, q)
		if err != nil {
			return nil, err
		}
	default:
		return nil, errors.New("unknown workspace operation")
	}
	args = append(args, "--")
	if q.Path != "" {
		args = append(args, q.Path)
	}
	return args, nil
}

func Filter(raw, search string) string {
	if search == "" {
		return raw
	}
	var matches strings.Builder
	for line := range strings.SplitSeq(raw, "\n") {
		if strings.Contains(line, search) {
			if matches.Len() != 0 {
				matches.WriteByte('\n')
			}
			matches.WriteString(line)
		}
	}
	return matches.String()
}
