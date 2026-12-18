package usecase_test

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestRewindRefusesInvalidKeysBeforeTakingLocks(t *testing.T) {
	s := &usecase.Service{}
	for _, keys := range [][2]string{{"../x", "ok"}, {"ok", "invalid!"}} {
		if err := s.Rewind(t.Context(), keys[0], keys[1], usecase.Rewind{}); !errors.Is(err, domain.ErrMissing) {
			t.Fatal(keys, err)
		}
	}
}

func seedRewind(t *testing.T) (*usecase.Service, domain.Thread) {
	t.Helper()
	ctx := t.Context()
	s := open(t, newStore(t), nil)
	s.Home, s.Workspaces = testHome, &testWork{}
	th := domain.Thread{ID: "id", Project: "/p", Epoch: 1, Workspace: domain.Workspace{Branch: "hive/id", Directory: "/checkout"}}
	turn := domain.Turn{Key: "a", At: th.Anchor(policy.Target{}, 0), Status: domain.Completed, After: domain.Snapshot{Tree: "tree", Head: "head"}}
	th.Head++
	if err := s.Tx.RunWritable(ctx, func(w tx.WritableTx) error {
		if err := s.Conversation.SaveTurn(ctx, w, turn); err != nil {
			return err
		}
		return s.Threads.SaveThread(ctx, w, th)
	}); err != nil {
		t.Fatal(err)
	}
	return s, th
}

func TestRewindRechecksOwnershipAndQueueBeforeCommit(t *testing.T) {
	for _, tc := range []struct {
		method string
		call   int
		want   error
	}{
		{"queue", 1, errStorage}, {"queue", 2, errStorage},
		{"full", 1, usecase.ErrWaiting}, {"full", 2, usecase.ErrWaiting},
		{"missingThread", 1, domain.ErrMissing}, {"missingThread", 2, usecase.ErrChanged},
		{"workspace", 1, errStorage},
	} {
		t.Run(fmt.Sprint(tc.method, tc.call), func(t *testing.T) {
			s, old := seedRewind(t)
			err := inject(s, tc.method, tc.call).Rewind(t.Context(), "id", "a", usecase.Rewind{Files: true})
			if !errors.Is(err, tc.want) {
				t.Fatal(err)
			}
			if got := assertContext(t, s, "id", "a"); got != old {
				t.Fatal(got, old)
			}
		})
	}
}

func TestFileRewindRequiresAdapterAndDoesNotBlockOtherDirectories(t *testing.T) {
	s, old := seedRewind(t)
	ctx := t.Context()
	opts := usecase.Rewind{Files: true}
	s.Workspaces = nil
	if err := s.Rewind(ctx, "id", "a", opts); err == nil {
		t.Fatal("rewound without an adapter")
	}
	if got := assertContext(t, s, "id", "a"); got != old {
		t.Fatal(got)
	}
	s.Workspaces = &testWork{}
	if err := s.Tx.RunWritable(ctx, func(w tx.WritableTx) error {
		return s.Threads.SaveThread(ctx, w, domain.Thread{ID: "other", Project: "/other"})
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Rewind(ctx, "id", "a", opts); err != nil {
		t.Fatal(err)
	}
	got := assertContext(t, s, "id", "a")
	if !got.Updated.Equal(time.Unix(7, 0)) || got.Workspace.Directory != testHome+"/worktrees/id-rewind-2" || got.Workspace.Branch != "hive/id-rewind-2" {
		t.Fatal(got)
	}
}

func TestRewindMustLeaveAncestryReadable(t *testing.T) {
	ctx := t.Context()
	s := open(t, newStore(t), nil)
	// Seed a chain in a single transaction. Each segment has one finished turn.
	var leaf domain.Thread
	err := s.Tx.RunWritable(ctx, func(w tx.WritableTx) error {
		var prefix string
		for i := 0; i <= 128; i++ {
			id := fmt.Sprint(i)
			leaf = domain.Thread{Project: "/p", ID: id, Epoch: 1, Prefix: prefix}
			end := domain.Turn{Key: id, At: leaf.Anchor(policy.Target{}, 0), Status: domain.Completed}
			if err := s.Conversation.SaveTurn(ctx, w, end); err != nil {
				return err
			}
			leaf.Head++
			if err := s.Threads.SaveThread(ctx, w, leaf); err != nil {
				return err
			}
			prefix = id
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Rewind(ctx, "128", "128", usecase.Rewind{}); !errors.Is(err, usecase.ErrAncestry) {
		_, readErr := s.Context(ctx, "128")
		t.Fatalf("rewind = %v, subsequent read = %v", err, readErr)
	}
	line, err := s.Context(ctx, "128")
	if err != nil || line.Thread != leaf || len(line.Turns) != 129 {
		t.Fatal(err, line.Thread, len(line.Turns))
	}
	if err := s.Rewind(ctx, "128", "128", usecase.Rewind{Before: true}); err != nil {
		t.Fatal(err)
	}
	line, err = s.Context(ctx, "128")
	if err != nil || line.Thread.Prefix != "127" || len(line.Turns) != 128 || line.Turns[127].Key != "127" {
		t.Fatal(err, line.Thread, len(line.Turns))
	}
}
