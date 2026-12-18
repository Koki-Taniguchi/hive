package usecase_test

import (
	"errors"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/catalog"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func importedThread(t *testing.T, s *usecase.Service) domain.Thread {
	t.Helper()
	ctx := t.Context()
	v, err := s.Import(ctx, "/project", imported(t, "one", "!response"), false)
	if err != nil {
		t.Fatal(err)
	}
	data, err := s.Show(ctx, v.Thread)
	if err != nil || data.Thread.Head != 1 {
		t.Fatal(data, err)
	}
	return data.Thread
}

func TestImportNeverAppendsAcrossAnOwnershipChange(t *testing.T) {
	for _, tc := range []struct {
		name string
		want error
	}{
		{"project", domain.ErrConflict}, {"epoch", usecase.ErrDiverged},
		{"head", usecase.ErrDiverged}, {"pending", domain.ErrBusy}, {"active", domain.ErrBusy},
		{"removed", usecase.ErrChanged}, {"modified", usecase.ErrChanged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newStore(t)
			s, peer := open(t, fixture, nil), open(t, fixture, nil)
			ctx := t.Context()
			th := importedThread(t, s)
			switch tc.name {
			case "project":
				th.Project = "/other"
				saveThread(t, s, th)
			case "epoch":
				th.Epoch++
				saveThread(t, s, th)
			case "head":
				th.Head++
				saveThread(t, s, th)
			case "active":
				th.Active = "local"
				saveThread(t, s, th)
			case "pending":
				if err := s.Tx.RunWritable(ctx, func(w tx.WritableTx) error {
					return s.Outbox.Reserve(ctx, w, domain.Effect{Thread: th.ID, Key: "pending"})
				}); err != nil {
					t.Fatal(err)
				}
			case "removed":
				s = inject(s, "missingThread", 2)
			case "modified":
				s.Tx = &interleave{Runner: s.Tx, before: func() {
					th.Title = "changed elsewhere"
					saveThread(t, peer, th)
				}}
			}
			got, err := s.Import(ctx, "/project", imported(t, "one", "!response", "two"), false)
			if !errors.Is(err, tc.want) || got != (usecase.ImportResult{}) {
				t.Fatal(got, err)
			}
			v, err := peer.Show(ctx, th.ID)
			if err != nil || v.Thread != th || len(v.Turns) != 1 {
				t.Fatal(v, err)
			}
		})
	}
}

func TestImportWakesSettledThreadWithoutBackdatingIt(t *testing.T) {
	s := open(t, newStore(t), nil)
	th := importedThread(t, s)
	th.Layout.Position = catalog.Position{Section: catalog.Settled, Pinned: true}
	th.Updated = time.Unix(5, 0).UTC()
	saveThread(t, s, th)
	got, err := s.Import(t.Context(), "/project", imported(t, "one", "!response", "two"), false)
	if err != nil || got.Added != 1 {
		t.Fatal(got, err)
	}
	data, err := s.Show(t.Context(), th.ID)
	if err != nil || data.Thread.Layout.Section != catalog.Active || !data.Thread.Layout.Pinned || data.Thread.Updated != th.Updated {
		t.Fatal(data, err)
	}
}
