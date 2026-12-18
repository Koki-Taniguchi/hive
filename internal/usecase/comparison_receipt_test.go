package usecase_test

import (
	"context"
	"encoding/hex"
	"errors"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/repository"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
)

type partialReceipt struct {
	repository.Receipts
	key string
	err error
}

func (p partialReceipt) Receipt(ctx context.Context, r tx.ReadOnlyTx, key string) (domain.Receipt, bool, error) {
	rec, ok, err := p.Receipts.Receipt(ctx, r, key)
	if key != p.key || err != nil || !ok {
		return rec, ok, err
	}
	if p.err != nil {
		return rec, true, p.err
	}
	rec.ComparisonBase = ""
	return rec, true, nil
}

func TestComparisonUsesOnlyACompleteReceipt(t *testing.T) {
	s, c, choices := testComparison(t)
	ctx := t.Context()
	if _, err := s.PrepareComparison(ctx, c, choices); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx.RunReadOnly(ctx, func(r tx.ReadOnlyTx) error {
		rec, ok, err := s.Receipts.Receipt(ctx, r, c.Key)
		digest, parseErr := hex.DecodeString(rec.Fingerprint)
		if err != nil || !ok || parseErr != nil || len(digest) != 32 || rec.ComparisonBase != "c1" {
			t.Fatal(rec, ok, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s.Workspaces.(*revisions).lookup = func(string, string) (string, error) { t.Fatal("retried unusable receipt against HEAD"); return "", nil }
	for _, err := range []error{nil, errStorage} {
		other := *s
		other.Receipts = partialReceipt{Receipts: s.Receipts, key: c.Key, err: err}
		want := errStorage
		if err == nil {
			want = domain.ErrConflict
		}
		if _, e := other.PrepareComparison(ctx, c, choices); !errors.Is(e, want) {
			t.Fatal(e, want)
		}
	}
}

func TestComparisonChecksEveryMemberBeforeReusingGroup(t *testing.T) {
	for _, kind := range []string{"unknown_group", "different_input", "later_queued", "thread_without_receipt"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			s, c, choices := testComparison(t)
			v, err := s.PrepareComparison(ctx, c, choices)
			if err != nil {
				t.Fatal(err)
			}
			firstMember := v.Request(c, v.Members[0])
			switch kind {
			case "unknown_group":
				s, _, _ = testComparison(t)
				send(t, s, firstMember)
			case "different_input":
				firstMember.Text = "different"
				send(t, s, firstMember)
			case "later_queued":
				send(t, s, firstMember)
				send(t, s, first("root"))
				queueItems(t, s, v.Members[2].Key)
			case "thread_without_receipt":
				saveThread(t, s, domain.Thread{ID: v.Members[1].Key, Project: "/project", Epoch: 1})
			}
			if _, err := s.PrepareComparison(ctx, c, choices); !errors.Is(err, domain.ErrConflict) {
				t.Fatal(err)
			}
		})
	}
}

func TestComparisonRequiresCommitReaderBeforeReceiptLookup(t *testing.T) {
	s, c, choices := testComparison(t)
	s.Workspaces = &testWork{}
	if _, err := inject(s, "receipt", 1).PrepareComparison(t.Context(), c, choices); err == nil || errors.Is(err, errStorage) {
		t.Fatal(err)
	}
}

func TestComparisonRequiresAnAbsoluteHomeBeforeResolvingHead(t *testing.T) {
	s, c, choices := testComparison(t)
	s.Home = "relative"
	s.Workspaces.(*revisions).lookup = func(string, string) (string, error) { t.Fatal("resolved HEAD"); return "", nil }
	if _, err := s.PrepareComparison(t.Context(), c, choices); err == nil {
		t.Fatal("invalid home")
	}
}

func TestComparisonDoesNotPinAPartialGitResult(t *testing.T) {
	s, c, choices := testComparison(t)
	s.Workspaces.(*revisions).lookup = func(string, string) (string, error) { return "partial", errStorage }
	if _, err := s.PrepareComparison(t.Context(), c, choices); !errors.Is(err, errStorage) {
		t.Fatal(err)
	}
	s.Workspaces.(*revisions).lookup = func(string, string) (string, error) { return "final", nil }
	if v, err := s.PrepareComparison(t.Context(), c, choices); err != nil || v.Base != "final" {
		t.Fatal(v, err)
	}
}
