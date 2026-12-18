package usecase_test

import (
	"context"
	"errors"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

type permissionDriver struct {
	modes []policy.Permission
	err   error
}

func (d *permissionDriver) run(_ context.Context, q agent.Request, _ agent.Hooks) (agent.Result, error) {
	d.modes = append(d.modes, q.Permission)
	return agent.Result{Text: "done", Session: q.Key}, d.err
}

func (d *permissionDriver) submit(t *testing.T, s *usecase.Service, c usecase.Submit, want policy.Permission) domain.Turn {
	t.Helper()
	n := len(d.modes)
	v := send(t, s, c)
	if v.Replayed || v.Turn.At.Permission != want || len(d.modes) != n+1 || d.modes[n] != want {
		t.Fatal(c, v, d.modes, want)
	}
	return v.Turn
}

func withPermission(t *testing.T, provider string, mode policy.Permission) (*usecase.Service, *permissionDriver) {
	t.Helper()
	d := new(permissionDriver)
	s := open(t, newStore(t), d.run)
	c := first("root")
	c.Provider, c.Permission = provider, mode
	d.submit(t, s, c, mode)
	return s, d
}

func TestPermissionReplayCannotElevateAnExistingReceipt(t *testing.T) {
	store := newStore(t)
	var d permissionDriver
	c := first("root")
	c.Provider, c.Permission = "codex", policy.WorkspaceWrite
	d.submit(t, open(t, store, d.run), c, c.Permission)
	s := open(t, store, d.run)
	if o := send(t, s, c); !o.Replayed || o.Turn.At.Permission != policy.WorkspaceWrite {
		t.Fatal(o)
	}
	c.Permission = policy.Bypass
	if _, err := s.Send(t.Context(), c, agent.Hooks{}); !errors.Is(err, domain.ErrConflict) || len(d.modes) != 1 {
		t.Fatal(err, d.modes)
	}
	if v := d.submit(t, s, follow("same"), policy.WorkspaceWrite); v.Route != policy.Resume {
		t.Fatal(v)
	}
}

func TestPermissionForkStartsAtDefaultWithoutDowngradingParent(t *testing.T) {
	s, d := withPermission(t, "codex", policy.WorkspaceWrite)
	d.submit(t, s, usecase.Submit{Key: "fork", Parent: "root", Text: "question"}, "")
	d.submit(t, s, follow("parent"), policy.WorkspaceWrite)
}

func TestPermissionOnDirectProviderSwitch(t *testing.T) {
	s, d := withPermission(t, "codex", policy.Auto)
	c := follow("next")
	c.Provider = "claude"
	d.submit(t, s, c, "")
}

func TestPermissionOnConfigurationChange(t *testing.T) {
	for _, tc := range []struct {
		name, provider, model string
		want                  policy.Permission
	}{
		{"model", "", "new-model", policy.Auto},
		{"provider", "codex", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, d := withPermission(t, "claude", policy.Auto)
			if err := s.Configure(t.Context(), "root", tc.provider, tc.model); err != nil {
				t.Fatal(err)
			}
			d.submit(t, s, follow("next"), tc.want)
		})
	}
}

func TestFailedTurnDropsPermission(t *testing.T) {
	s, d := withPermission(t, "claude", policy.AcceptEdits)
	d.err = errors.New("not supported by profile")
	if v := d.submit(t, s, follow("failure"), policy.AcceptEdits); v.Status != domain.Failed || v.Failure != d.err.Error() {
		t.Fatal(v)
	}
	d.err = nil
	d.submit(t, s, follow("after"), "")
}

func TestBypassIsSingleUse(t *testing.T) {
	s, d := withPermission(t, "codex", policy.Bypass)
	if v := d.submit(t, s, follow("next"), ""); v.Route != policy.Handoff {
		t.Fatal(v)
	}
}

func TestConversationChangesDropPermission(t *testing.T) {
	for _, action := range []string{"move", "clear", "rewind", "reset"} {
		t.Run(action, func(t *testing.T) {
			s, d := withPermission(t, "codex", policy.Auto)
			ctx := t.Context()
			next := follow("after")
			var err error
			switch action {
			case "move":
				err = s.Move(ctx, "root", "/other")
			case "clear":
				err = s.Clear(ctx, "root")
			case "rewind":
				err = s.Rewind(ctx, "root", "root", usecase.Rewind{})
			case "reset":
				next.Permission = policy.Default
			}
			if err != nil {
				t.Fatal(err)
			}
			d.submit(t, s, next, "")
		})
	}
}

func TestInvalidPermissionCannotReserveAnID(t *testing.T) {
	s, d := withPermission(t, "codex", policy.Auto)
	ctx := t.Context()
	c := follow("retry")
	c.Permission = policy.AcceptEdits
	if _, err := s.Send(ctx, c, agent.Hooks{}); err == nil {
		t.Fatal("invalid mode ran")
	}
	if _, err := s.Enqueue(ctx, c, "S"); err == nil || len(d.modes) != 1 {
		t.Fatal(err, d.modes)
	}
	c.Permission = policy.Default
	d.submit(t, s, c, "")
}

func TestQueueDoesNotBorrowOrPassOnPermission(t *testing.T) {
	ctx := t.Context()
	var observed policy.Permission
	s := open(t, newStore(t), func(ctx context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
		observed = r.Permission
		return agent.Result{}, nil
	})
	c := first("root")
	c.Provider = "codex"
	c.Permission = policy.Auto
	send(t, s, c)
	queueItems(t, s, "bounded")
	q := follow("explicit")
	q.Permission = policy.WorkspaceWrite
	if _, err := s.Enqueue(ctx, q, "S"); err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct {
		key  string
		mode policy.Permission
	}{{"bounded", ""}, {"explicit", policy.WorkspaceWrite}} {
		v := runNext(t, s, "S", item.key)
		if !v.Queued || v.At.Permission != item.mode || observed != item.mode {
			t.Fatal(v, observed)
		}
	}
	if v := send(t, s, follow("manual")); v.Turn.Queued || observed != "" {
		t.Fatal(v, observed)
	}
}

func TestStalePermissionViewCannotEscalate(t *testing.T) {
	calls := 0
	s := open(t, newStore(t), func(ctx context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
		calls++
		return agent.Result{}, nil
	})
	q := first("root")
	q.Provider = "codex"
	q.Permission = policy.Auto
	send(t, s, q)
	view := follow("stale")
	view.ExpectedPermission = policy.Default
	if _, err := s.Send(t.Context(), view, agent.Hooks{}); !errors.Is(err, usecase.ErrChanged) || calls != 1 {
		t.Fatal(err, calls)
	}
	view.ExpectedPermission = policy.Auto
	if v := send(t, s, view); v.Turn.At.Permission != policy.Auto || calls != 2 {
		t.Fatal(v, calls)
	}
	change := follow("explicit")
	change.ExpectedPermission = policy.WorkspaceWrite
	change.Permission = policy.Auto
	if v := send(t, s, change); v.Turn.At.Permission != policy.Auto {
		t.Fatal(v)
	}
	drop := follow("drop")
	drop.ExpectedPermission, drop.Permission = policy.WorkspaceWrite, policy.Default
	if v := send(t, s, drop); v.Turn.At.Permission != "" {
		t.Fatal(v)
	}
	downgraded := follow("downgraded")
	downgraded.ExpectedPermission = policy.Auto
	if v := send(t, s, downgraded); v.Turn.At.Permission != "" {
		t.Fatal(v)
	}
}
