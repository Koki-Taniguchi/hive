package usecase_test

import (
	"context"
	"errors"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
)

func TestObserverTurnIsScopedAndRedacted(t *testing.T) {
	s := open(t, newStore(t), func(context.Context, agent.Request, agent.Hooks) (agent.Result, error) {
		return agent.Result{Text: "yes", Session: "native"}, nil
	})
	send(t, s, first("key"))
	e := domain.Effect{Thread: "key", Key: "key"}
	v, err := s.ObservedTurn(t.Context(), e)
	if err != nil || v.Reply.Text != "yes" || v.Reply.Session != "" || v.GrantHash != "" {
		t.Fatal(v, err)
	}
	if _, err = inject(s, "turn", 1).ObservedTurn(t.Context(), e); !errors.Is(err, errStorage) {
		t.Fatal(err)
	}
	other := *s
	v.Key = "other"
	other.Conversation = turnSnapshot{Conversation: s.Conversation, turn: v, found: true}
	if got, err := other.ObservedTurn(t.Context(), e); !errors.Is(err, domain.ErrStale) || got.Key != "" || got.Reply.Text != "" {
		t.Fatal(got, err)
	}
	for _, e := range []domain.Effect{{Thread: "other", Key: "key"}, {Thread: "key", Key: "unknown"}} {
		if _, err = s.ObservedTurn(t.Context(), e); !errors.Is(err, domain.ErrStale) {
			t.Fatal(err)
		}
	}
}
