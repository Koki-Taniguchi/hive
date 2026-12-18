package usecase_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/repository"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

type effectSnapshot struct {
	repository.Outbox
	effect domain.Effect
	found  bool
}

func (f effectSnapshot) FindEffect(context.Context, tx.ReadOnlyTx, string) (domain.Effect, bool, error) {
	return f.effect, f.found, nil
}

// Construct the durable grant independently of Send. The CLI, its process,
// and the implementation that issues grants are not part of access tests.
func grantRecord(g agent.Grant, access policy.Tools) domain.Turn {
	digest := sha256.Sum256([]byte(g.Run + "\x00" + g.Secret))
	at := policy.Anchor{Thread: "root", Project: "/project", Epoch: 1, Target: policy.Target{Provider: "codex"}, Tools: access}
	return domain.Turn{Key: g.Run, Status: domain.Running, At: at, GrantHash: fmt.Sprintf("%x", digest)}
}

func toolService(t *testing.T, access policy.Tools) (*usecase.Service, agent.Grant) {
	t.Helper()
	ctx := t.Context()
	s := open(t, newStore(t), nil)
	s.Agents = nil
	g := agent.Grant{Run: "current", Secret: "fixture"}
	turn := grantRecord(g, access)
	err := s.Tx.RunWritable(ctx, func(w tx.WritableTx) error {
		th := domain.Thread{ID: "root", Epoch: 1, Head: 1, Project: "/project", Title: "current work", Active: g.Run}
		if err := s.Threads.SaveThread(ctx, w, th); err != nil {
			return err
		}
		if err := s.Conversation.SaveTurn(ctx, w, turn); err != nil {
			return err
		}
		return s.Outbox.Reserve(ctx, w, domain.Effect{Thread: th.ID, Key: g.Run})
	})
	if err != nil {
		t.Fatal(err)
	}
	release, ok, err := s.Locks.TryThreadLock(ctx, "root")
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	t.Cleanup(release)
	return s, g
}

func TestToolGrantChecksEachRecordField(t *testing.T) {
	access := policy.Tools{Enabled: true, Project: true}
	s, grant := toolService(t, access)
	if got, err := inject(s, "memory", 1).ToolAccess(t.Context(), grant); err != nil || got != access {
		t.Fatal(got, err)
	}
	for _, kind := range []string{"missing", "empty_secret", "key", "finished", "disabled", "digest", "retired", "changed_run", "changed_thread"} {
		t.Run(kind, func(t *testing.T) {
			subject := *s
			subject.Locks = inject(s, "lock", 1).Locks
			g := grant
			if kind == "empty_secret" {
				g.Secret = ""
			}
			turn := turnSnapshot{Conversation: s.Conversation, turn: grantRecord(g, access), found: true}
			effect := effectSnapshot{Outbox: s.Outbox, effect: domain.Effect{Thread: "root", Key: g.Run}, found: true}
			switch kind {
			case "missing":
				turn.found = false
			case "key":
				turn.turn.Key = "other"
			case "finished":
				turn.turn.Status = domain.Completed
			case "disabled":
				turn.turn.At.Tools.Enabled = false
			case "digest":
				g.Secret = "mismatch"
			case "retired":
				effect.found = false
			case "changed_run":
				effect.effect.Key = "other"
			case "changed_thread":
				effect.effect.Thread = "other"
			}
			subject.Conversation, subject.Outbox = turn, effect
			if got, err := subject.ToolAccess(t.Context(), g); !errors.Is(err, usecase.ErrToolDenied) || got != (policy.Tools{}) {
				t.Fatal(got, err)
			}
		})
	}
}

func TestToolAccessReleasesAnUnownedLock(t *testing.T) {
	s := open(t, newStore(t), nil)
	g := agent.Grant{Run: "abandoned", Secret: "fixture"}
	s.Conversation = turnSnapshot{Conversation: s.Conversation, turn: grantRecord(g, policy.Tools{Enabled: true}), found: true}
	s.Outbox = effectSnapshot{Outbox: s.Outbox, effect: domain.Effect{Thread: "root", Key: g.Run}, found: true}
	for range 2 {
		if _, err := s.ToolAccess(t.Context(), g); !errors.Is(err, usecase.ErrToolDenied) {
			t.Fatal(err)
		}
	}
	release, ok, err := s.Locks.TryThreadLock(t.Context(), "root")
	if err != nil || !ok {
		t.Fatal("lock retained", err)
	}
	release()
}

func TestAutomaticGrantDoesNotReviveWhenMemoryIsEnabledAgain(t *testing.T) {
	ctx := t.Context()
	access := policy.Tools{Enabled: true, Project: true, Write: true, AutoSince: 1}
	s, g := toolService(t, access)
	for i, on := range []bool{true, false, true} {
		if err := s.SetAutomatic(ctx, "/project", on); err != nil {
			t.Fatal(err)
		}
		caller := s
		if i != 0 {
			caller = inject(s, "lock", 1)
		}
		got, err := caller.ToolAccess(ctx, g)
		if i == 0 {
			if err != nil || got != access {
				t.Fatal(got, err)
			}
		} else if !errors.Is(err, usecase.ErrToolDenied) || got != (policy.Tools{}) {
			t.Fatal(i, got, err)
		}
	}
}

func TestToolAccessPropagatesStorageErrors(t *testing.T) {
	s, g := toolService(t, policy.Tools{Enabled: true, AutoSince: 1})
	ctx := t.Context()
	if err := s.SetAutomatic(ctx, "/project", true); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"turn", "find", "memory", "lock"} {
		if got, err := inject(s, method, 1).ToolAccess(ctx, g); !errors.Is(err, errStorage) || got != (policy.Tools{}) {
			t.Fatal(method, got, err)
		}
	}
}
