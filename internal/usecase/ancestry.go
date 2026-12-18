package usecase

import (
	"context"
	"errors"
	"slices"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
)

const maxPrefixes = 128

var ErrAncestry = errors.New("invalid thread ancestry or more than 128 links")

type historyReader interface {
	History(context.Context, tx.ReadOnlyTx, string) ([]domain.Turn, error)
	Turn(context.Context, tx.ReadOnlyTx, string) (domain.Turn, bool, error)
}

// At the depth limit, turns in the latest segment can still be read
// but cannot be made the anchor of another fork or rewind.
type ancestry struct {
	turns       []domain.Turn
	inheritable int
}

func (a ancestry) prefixAt(i int) (string, error) {
	if i < 0 || i >= len(a.turns) {
		return "", domain.ErrMissing
	}
	if i >= a.inheritable {
		return "", ErrAncestry
	}
	return a.turns[i].Key, nil
}

func (s *Service) contextTurns(ctx context.Context, r tx.ReadOnlyTx, t domain.Thread) ([]domain.Turn, error) {
	a, err := readAncestry(ctx, r, s.Conversation, t)
	return a.turns, err
}

// Each prefix points to one immutable, finished turn. The anchor on that turn
// preserves its own prefix even after the original thread advances or clears.
func readAncestry(ctx context.Context, r tx.ReadOnlyTx, src historyReader, t domain.Thread) (ancestry, error) {
	var segments [][]domain.Turn
	seen := map[string]bool{}
	for {
		items, err := src.History(ctx, r, t.ID)
		if err != nil {
			return ancestry{}, err
		}
		var segment []domain.Turn
		for _, v := range items {
			if v.At.Epoch == t.Epoch && v.At.Project == t.Project && v.At.Head < t.Head && v.Status != domain.Running {
				segment = append(segment, v)
			}
		}
		segments = append(segments, segment)
		if t.Prefix == "" {
			slices.Reverse(segments)
			turns := slices.Concat(segments...)
			n := len(turns)
			if len(seen) == maxPrefixes {
				n -= len(segments[maxPrefixes])
			}
			return ancestry{turns: turns, inheritable: n}, nil
		}
		if seen[t.Prefix] || len(seen) >= maxPrefixes {
			return ancestry{}, ErrAncestry
		}
		seen[t.Prefix] = true
		end, ok, err := src.Turn(ctx, r, t.Prefix)
		if err != nil {
			return ancestry{}, err
		}
		if !ok || end.Status == domain.Running || end.At.Project != t.Project {
			return ancestry{}, domain.ErrStale
		}
		t.ID, t.Epoch, t.Head, t.Prefix = end.At.Thread, end.At.Epoch, end.At.Head+1, end.At.Prefix
	}
}
