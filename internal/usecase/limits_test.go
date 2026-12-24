package usecase_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

type withProbe struct {
	runFunc
	read func(context.Context, string) (agent.Allowance, error)
}

func (r withProbe) Resolve(p, m string) (agent.Connection, error) {
	c, err := r.runFunc.Resolve(p, m)
	if p != "pi" {
		c.ReadLimits = func(ctx context.Context) (agent.Allowance, error) { return r.read(ctx, p) }
	}
	return c, err
}
func TestRefreshWithoutSession(t *testing.T) {
	synctest.Test(t, refreshWithoutSession)
}

func refreshWithoutSession(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	fixture := newStore(t)
	model := runFunc(func(context.Context, agent.Request, agent.Hooks) (agent.Result, error) {
		t.Fatal("usage ran a model")
		return agent.Result{}, nil
	})
	s := open(t, fixture, model)
	allow, count := false, int64(2)
	before := s.Now()
	// Synchronize the three probes. They must run outside any journal transaction.
	started := make(chan string, 3)
	release := make(chan struct{})
	s.Agents = withProbe{model, func(ctx context.Context, name string) (agent.Allowance, error) {
		started <- name
		select {
		case <-ctx.Done():
			return agent.Allowance{}, ctx.Err()
		case <-release:
		}
		switch name {
		case "agy":
			return agent.Allowance{}, agent.ErrNotInstalled
		case "claude":
			return agent.Allowance{}, errors.New("private failure")
		}
		return agent.Allowance{Allowed: &allow, Resets: &count, Windows: []agent.Quota{{Name: "week", UsedPercent: 75}}}, nil
	}}
	synced := make(chan error, 1)
	go func() {
		defer close(release)
		for range 3 {
			select {
			case <-started:
			case <-ctx.Done():
				synced <- ctx.Err()
				return
			}
		}
		synced <- s.Tx.RunWritable(ctx, func(tx.WritableTx) error { return nil })
	}()
	result, err := s.CheckUsage(ctx, "", true)
	if e := <-synced; e != nil || err != nil || len(result) != 4 {
		t.Fatal(result, e, err)
	}
	for i, want := range []string{"not_installed", "unavailable", "updated", "unsupported"} {
		if result[i].Check != want || result[i].Thread != "" || !result[i].Ended.IsZero() {
			t.Fatal(i, result[i])
		}
	}
	verify := func(v usecase.Observation) {
		t.Helper()
		if v.Target.Provider != "codex" || v.Allowed == nil || *v.Allowed || v.Resets == nil || *v.Resets != 2 || !v.AccountAt.Equal(before) || !v.LimitsAt.Equal(before) || v.Source != "account" || len(v.Usage.Limits) != 1 || v.Usage.Limits[0].UsedPercent != 75 {
			t.Fatal(v)
		}
	}
	verify(result[2])
	allow, count = true, 3
	result[2].Usage.Limits[0].UsedPercent = 1
	s = open(t, fixture, model)
	got, err := s.Usage(ctx, "")
	if err != nil || len(got) != 1 || got[0].Check != "" {
		t.Fatal(got, err)
	}
	verify(got[0])
	got, err = s.CheckUsage(ctx, "codex", false)
	if err != nil || len(got) != 1 {
		t.Fatal(got, err)
	}
	verify(got[0])
	rep, err := s.Report(ctx, "", "7d", "", "")
	if err != nil || len(rep.Rows) > 0 {
		t.Fatal(rep, err)
	}
}

func TestRefreshFallbackAndScope(t *testing.T) {
	ctx := t.Context()
	model := runFunc(func(context.Context, agent.Request, agent.Hooks) (agent.Result, error) {
		return agent.Result{Usage: agent.Usage{Limits: []agent.Quota{{Name: "week", UsedPercent: 8}}}}, nil
	})
	s := open(t, newStore(t), model)
	s.Agents = withProbe{model, func(ctx context.Context, p string) (agent.Allowance, error) {
		if p == "claude" {
			return agent.Allowance{}, nil
		}
		return agent.Allowance{Windows: []agent.Quota{{Name: "week", UsedPercent: 72}}}, nil
	}}
	current := time.Unix(7, 0)
	s.Now = func() time.Time { return current }
	send(t, s, usecase.Submit{Key: "x", Project: "/project", Provider: "claude", Text: "test"})
	send(t, s, usecase.Submit{Key: "y", Project: "/project", Provider: "codex", Text: "test"})
	current = time.Unix(8, 0)
	v, err := s.CheckUsage(ctx, "claude", true)
	if err != nil || len(v) != 1 || v[0].Check != "no_data" || v[0].Source != "turn" || v[0].Usage.Limits[0].UsedPercent != 8 || v[0].LimitsAt.Unix() != 7 {
		t.Fatal(v, err)
	}
	if _, err = s.CheckUsage(ctx, "codex", true); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"x", "y"} {
		v, err = s.Usage(ctx, id)
		if err != nil || len(v) != 1 || v[0].Thread != id || (v[0].Source == "account") != (id == "y") {
			t.Fatal(v, err)
		}
	}
	s.CheckProvider = func(string) error { return errors.New("denied") }
	if v, err = s.CheckUsage(ctx, "claude", true); err != nil || len(v) != 1 || v[0].Check != "disabled" {
		t.Fatal(v, err)
	}
	s.CheckProvider = nil
	current = time.Unix(9, 0)
	send(t, s, usecase.Submit{Thread: "y", Key: "z", Provider: "codex", Text: "other"})
	v, err = s.Usage(ctx, "y")
	if err != nil || len(v) != 1 || v[0].Source != "turn" || v[0].LimitsAt.Unix() != 9 || v[0].Usage.Limits[0].UsedPercent != 8 {
		t.Fatal(v, err)
	}
}
func TestUsageCacheRequiresNeitherLocksNorWrites(t *testing.T) {
	s := open(t, newStore(t), nil)
	s.Agents = withProbe{nil, func(context.Context, string) (agent.Allowance, error) { panic("cache mode invoked a probe") }}
	s.Tx = &interleave{Runner: s.Tx, before: func() { t.Fatal("unnecessary write") }}
	got, err := s.CheckUsage(t.Context(), "codex", false)
	if err != nil || len(got) != 1 || got[0].Check != "" || got[0].Target.Provider != "codex" || got[0].Target.Model != "" {
		t.Fatal(got, err)
	}
	got, err = s.CheckUsage(t.Context(), "pi", true)
	if err != nil || len(got) != 1 || got[0].Check != "unsupported" {
		t.Fatal(got, err)
	}
}

func TestQuotaResolutionStopsBeforeAnyProbe(t *testing.T) {
	var names []string
	s := usecase.Service{Agents: registryFunc(func(p, m string) (agent.Connection, error) {
		if m != "" {
			t.Fatalf("quota lookup must not select a model: %q", m)
		}
		names = append(names, p)
		if p == "claude" {
			return agent.Connection{}, errStorage
		}
		return agent.Connection{}, nil
	})}
	got, err := s.CheckUsage(t.Context(), "", true)
	if !errors.Is(err, errStorage) || got != nil || !slices.Equal(names, []string{"codex", "claude"}) {
		t.Fatal(got, err, names)
	}
}

func TestQuotaCancellationDiscardsResultBeforeOpeningTransaction(t *testing.T) {
	s := open(t, newStore(t), nil)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s.Agents = withProbe{nil, func(context.Context, string) (agent.Allowance, error) {
		cancel()
		return agent.Allowance{Allowed: new(true)}, nil
	}}
	s.Tx = &interleave{Runner: s.Tx, before: func() { t.Fatal("started a write after cancellation") }}
	if got, err := s.CheckUsage(ctx, "codex", true); got != nil || !errors.Is(err, context.Canceled) {
		t.Fatal(got, err)
	}
}

func TestProbePersistsAnExplicitFalseOrZero(t *testing.T) {
	for _, v := range []agent.Allowance{{Allowed: new(false)}, {Resets: new(int64(0))}} {
		s := open(t, newStore(t), nil)
		s.Agents = withProbe{nil, func(context.Context, string) (agent.Allowance, error) { return v, nil }}
		got, err := s.CheckUsage(t.Context(), "codex", true)
		if err != nil || len(got) != 1 || got[0].Check != "updated" {
			t.Fatal(got, err)
		}
		rows, err := s.Usage(t.Context(), "")
		if err != nil || len(rows) != 1 || !rows[0].AccountAt.Equal(s.Now()) || rows[0].Source != "" {
			t.Fatal(rows, err)
		}
		if (rows[0].Allowed == nil) != (v.Allowed == nil) || (rows[0].Resets == nil) != (v.Resets == nil) {
			t.Fatal(v, rows)
		}
	}
}

func TestQuotaBatchRollsBackAfterALaterWriteFailure(t *testing.T) {
	s := open(t, newStore(t), nil)
	s.Agents = withProbe{nil, func(context.Context, string) (agent.Allowance, error) {
		return agent.Allowance{Allowed: new(true)}, nil
	}}
	if _, err := inject(s, "savequota", 2).CheckUsage(t.Context(), "", true); !errors.Is(err, errStorage) {
		t.Fatal(err)
	}
	if rows, err := s.Usage(t.Context(), ""); err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
}

func TestQuotaErrors(t *testing.T) {
	ctx := t.Context()
	s := open(t, newStore(t), nil)
	s.Agents = withProbe{nil, func(context.Context, string) (agent.Allowance, error) {
		return agent.Allowance{Windows: []agent.Quota{{Name: "example"}}}, nil
	}}
	if _, err := s.CheckUsage(ctx, "missing", true); err == nil {
		t.Fatal("unknown accepted")
	}
	for _, what := range []string{"quotas", "savequota", "use", "threads"} {
		if _, err := inject(s, what, 1).CheckUsage(ctx, "codex", true); !errors.Is(err, errStorage) {
			t.Fatal(what, err)
		}
	}
	if got, err := inject(s, "upgrade", 1).CheckUsage(ctx, "codex", true); err != nil || len(got) != 1 || got[0].Check != "busy" {
		t.Fatal(got, err)
	}
	done, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.CheckUsage(done, "codex", true); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	s.Quotas = nil
	if _, err := s.CheckUsage(ctx, "codex", true); err == nil {
		t.Fatal("missing store")
	}
}
func (f *faultStore) Quotas(ctx context.Context, r tx.ReadOnlyTx) ([]domain.QuotaSnapshot, error) {
	if f.fail("quotas") {
		return nil, errStorage
	}
	return f.DB.Quotas(ctx, r)
}
func (f *faultStore) SaveQuota(ctx context.Context, w tx.WritableTx, x domain.QuotaSnapshot) error {
	if f.fail("savequota") {
		return errStorage
	}
	return f.DB.SaveQuota(ctx, w, x)
}
