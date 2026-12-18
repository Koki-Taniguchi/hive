package usecase_test

import (
	"errors"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/catalog"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/queue"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func saveThread(t *testing.T, s *usecase.Service, th domain.Thread) {
	t.Helper()
	ctx := t.Context()
	if err := s.Tx.RunWritable(ctx, func(w tx.WritableTx) error { return s.Threads.SaveThread(ctx, w, th) }); err != nil {
		t.Fatal(err)
	}
}

func TestThreadLookupDoesNotAcceptAPartialRead(t *testing.T) {
	ctx := t.Context()
	s := open(t, newStore(t), nil)
	saveThread(t, s, domain.Thread{ID: "id", Epoch: 1, Project: "/p"})
	if err := inject(s, "thread", 1).Clear(ctx, "bad!"); err == nil || errors.Is(err, errStorage) {
		t.Fatal("invalid ID reached storage", err)
	}
	if err := inject(s, "missingThread", 1).Clear(ctx, "id"); !errors.Is(err, domain.ErrMissing) {
		t.Fatal(err)
	}
	if _, err := inject(s, "history", 1).Show(ctx, "id"); !errors.Is(err, errStorage) {
		t.Fatal(err)
	}
	s.Conversation = turnSnapshot{Conversation: s.Conversation, turn: domain.Turn{Key: "run", At: policy.Anchor{Thread: "id"}}}
	if _, err := s.ObservedTurn(ctx, domain.Effect{Thread: "id", Key: "run"}); !errors.Is(err, domain.ErrStale) {
		t.Fatal(err)
	}
}

func TestChangingProfileOrProviderDropsPreviousPermission(t *testing.T) {
	for _, tc := range []struct {
		name, profile, provider, model, wantModel string
		want                                      policy.Permission
	}{
		{"provider", "profile", "claude", "", "", ""},
		{"profile", "old", "codex", "", "existing", ""},
		{"model", "profile", "", "next", "next", policy.Auto},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := open(t, newStore(t), nil)
			before := domain.Thread{ID: "id", Epoch: 1, Project: "/p", Permission: policy.Auto, LimitedBy: "old", Target: policy.Target{Provider: "codex", Profile: tc.profile, Model: "existing"}}
			saveThread(t, s, before)
			if err := s.Configure(t.Context(), "id", tc.provider, tc.model); err != nil {
				t.Fatal(err)
			}
			got := assertContext(t, s, "id")
			if got.Permission != tc.want || got.LimitedBy != "" || got.Target.Model != tc.wantModel || got.Target.Profile != "profile" || !got.Updated.Equal(time.Unix(7, 0)) {
				t.Fatal(got)
			}
		})
	}
}

func TestClearAndMoveResetConversationButKeepIdentity(t *testing.T) {
	for _, method := range []string{"clear", "move", "leave-worktree"} {
		t.Run(method, func(t *testing.T) {
			s := open(t, newStore(t), nil)
			th := domain.Thread{ID: "id", Epoch: 11, Head: 2, Project: "/p", Permission: policy.Auto, LimitedBy: "rate", Prefix: "parent", CompactedThrough: "old", Plan: true, Workspace: domain.Workspace{Branch: "b", Directory: "/dir"}}
			saveThread(t, s, th)
			want := domain.Thread{ID: "id", Epoch: 12, Project: "/p", Updated: time.Unix(7, 0).UTC(), Plan: true}
			var err error
			switch method {
			case "clear":
				want.Workspace = th.Workspace
				want.Plan = false
				err = s.Clear(t.Context(), th.ID)
			case "move":
				want.Project = "/other"
				err = s.Move(t.Context(), th.ID, want.Project)
			case "leave-worktree":
				err = s.Move(t.Context(), th.ID, th.Project)
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := assertContext(t, s, "id"); got != want {
				t.Fatal(got, want)
			}
		})
	}
}

func TestCannotForkInactiveSourceOrRewindAnActiveRun(t *testing.T) {
	s := open(t, newStore(t), nil)
	th := domain.Thread{ID: "archived", Project: "/p", Layout: catalog.Layout{Position: catalog.Position{Section: catalog.Archived}}}
	saveThread(t, s, th)
	for _, id := range []string{"archived", "missing"} {
		if _, err := s.Send(t.Context(), usecase.Submit{Key: "fork", Parent: id, WorkspaceOnly: true, Text: "ask"}, agent.Hooks{}); !errors.Is(err, domain.ErrMissing) {
			t.Error(id, err)
		}
	}
	if err := interruptedStore(t, "id").Rewind(t.Context(), "id", "run-id", usecase.Rewind{}); !errors.Is(err, domain.ErrBusy) {
		t.Fatal(err)
	}
}

func TestStatusReportsOnlyTheLimitAtTheExactHead(t *testing.T) {
	s := open(t, newStore(t), nil)
	th := domain.Thread{ID: "t", Project: "/p", Target: policy.Target{Provider: "codex", Model: "m"}, Epoch: 4, Head: 5, LimitedBy: "key"}
	saveThread(t, s, th)
	original := s.Conversation
	for name, change := range map[string]func(*turnSnapshot){
		"missing":   func(s *turnSnapshot) { s.found = false },
		"request":   func(s *turnSnapshot) { s.turn.Key = "other" },
		"thread":    func(s *turnSnapshot) { s.turn.At.Thread = "other" },
		"target":    func(s *turnSnapshot) { s.turn.At.Target.Model = "other" },
		"epoch":     func(s *turnSnapshot) { s.turn.At.Epoch++ },
		"head":      func(s *turnSnapshot) { s.turn.At.Head-- },
		"completed": func(s *turnSnapshot) { s.turn.Status = domain.Completed },
		"no-limit":  func(s *turnSnapshot) { s.turn.Reply.Usage.Limit = nil },
	} {
		t.Run(name, func(t *testing.T) {
			snap := turnSnapshot{Conversation: original, found: true, turn: domain.Turn{Key: "key", At: th.Anchor(th.Target, 0), Status: domain.Failed}}
			snap.turn.At.Head--
			snap.turn.Reply.Usage.Limit = &agent.StopLimit{Kind: agent.RateLimit}
			change(&snap)
			local := *s
			local.Conversation = snap
			if got, err := local.Status(t.Context(), "t", ""); !errors.Is(err, domain.ErrStale) || got.Limit != nil {
				t.Fatal(err, got)
			}
		})
	}
}

func TestStatusDistinguishesPausedOnceAndRestartedWorkers(t *testing.T) {
	ctx := t.Context()
	for _, tc := range []struct {
		name         string
		size         int
		single       bool
		server       string
		paused, once bool
	}{
		{"empty", 0, false, "S", false, false},
		{"ready", 1, false, "S", false, false},
		{"once", 1, true, "S", false, true},
		{"other-worker", 1, true, "S2", true, false},
		{"offline", 1, false, "", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := open(t, newStore(t), nil)
			th := domain.Thread{ID: "id", Project: "/p", Epoch: 1}
			saveThread(t, s, th)
			if tc.size > 0 {
				err := s.Tx.RunWritable(ctx, func(w tx.WritableTx) error {
					return s.Queues.SaveQueue(ctx, w, th.ID, queue.State{Keys: []string{"next"}, Owner: "S", Once: tc.single})
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			got, err := s.Status(ctx, th.ID, tc.server)
			if err != nil || got.Thread != th || got.Waiting != tc.size || got.Paused != tc.paused || got.Once != tc.once {
				t.Fatal(got, err)
			}
		})
	}
}
