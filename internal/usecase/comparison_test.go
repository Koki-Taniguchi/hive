package usecase_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

type revisions struct {
	testWork
	lookup func(string, string) (string, error)
}

func (r *revisions) Commit(ctx context.Context, dir, name string) (string, error) {
	return r.lookup(dir, name)
}
func testComparison(t *testing.T) (*usecase.Service, usecase.Submit, []string) {
	s := open(t, newStore(t), nil)
	s.Agents = planningDriver{func(ctx context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
		return agent.Result{Text: "ok"}, nil
	}}
	s.Home = testHome
	s.Workspaces = &revisions{lookup: func(dir, name string) (string, error) {
		if dir != "/project" || name != "HEAD" {
			t.Error(dir, name)
		}
		return "c1", nil
	}}
	return s, usecase.Submit{Project: "/project", Text: "same", Key: "compare"}, []string{"a", "b/one", "b/two"}
}
func TestComparisonMustMatchEveryRequestedDestination(t *testing.T) {
	s, c, choices := testComparison(t)
	v, err := s.PrepareComparison(t.Context(), c, choices)
	if err != nil || !v.Matches(c.Key, choices) {
		t.Fatal(v, err)
	}
	for _, key := range []string{"", c.Key + "x"} {
		if v.Matches(key, choices) {
			t.Fatal("wrong group", key)
		}
	}
	for i := range choices {
		original := v.Members[i]
		for _, bad := range []usecase.Member{
			{Key: "different", Provider: original.Provider, Model: original.Model},
			{Key: original.Key, Provider: "other", Model: original.Model},
			{Key: original.Key, Provider: original.Provider},
		} {
			v.Members[i] = bad
			if v.Matches(c.Key, choices) {
				t.Fatal("substitution", i, bad)
			}
		}
		v.Members[i] = original
	}
	if v.Matches(c.Key, []string{"a", "b/two", "b/one"}) || v.Matches(c.Key, []string{"a", "b"}) {
		t.Fatal("reordered or partial group")
	}
	v.Base = ""
	if v.Matches(c.Key, choices) {
		t.Fatal("missing base")
	}
	for n := 1; n <= 9; n++ {
		v := usecase.Comparison{Key: "k", Base: "b"}
		var names []string
		for i := 1; i <= n; i++ {
			names = append(names, "antigravity/model/"+fmt.Sprint(i))
			v.Members = append(v.Members, usecase.Member{Key: fmt.Sprintf("k-%d", i), Provider: "agy", Model: "model/" + fmt.Sprint(i)})
		}
		if v.Matches("k", names) != (n >= 2 && n <= 8) {
			t.Fatal(n, v)
		}
	}
}

func TestComparePinsBeforeLaunchingAndRecoversPartialBatch(t *testing.T) {
	ctx := t.Context()
	s, c, choices := testComparison(t)
	s.Settings = func() (domain.Settings, error) {
		return domain.Settings{Defaults: domain.Preferences{Providers: map[string]domain.ProviderPreferences{"codex": {Model: "my-model", Permission: policy.Auto}}}}, nil
	}
	choices[0] = "codex"
	a, err := s.PrepareComparison(ctx, c, choices)
	if err != nil || a.Key != c.Key || a.Base != "c1" || !reflect.DeepEqual(a.Members, []usecase.Member{{Key: "compare-1", Provider: "codex", Model: "my-model"}, {Key: "compare-2", Provider: "b", Model: "one"}, {Key: "compare-3", Provider: "b", Model: "two"}}) {
		t.Fatal(a, err)
	}
	if list, err := s.List(ctx); err != nil || len(list) != 0 {
		t.Fatal(list, err)
	}
	first := a.Request(c, a.Members[0])
	if !first.Worktree || first.Base != "c1" || first.Text != c.Text || first.Permission != policy.Default || first.Model != "my-model" {
		t.Fatal(first)
	}
	if v := send(t, s, first); v.Replayed || v.Turn.Status != domain.Completed {
		t.Fatal(v)
	}
	s.Workspaces.(*revisions).lookup = func(string, string) (string, error) { t.Fatal("resolved the base twice"); return "", errStorage }
	b, err := s.PrepareComparison(ctx, c, choices)
	if err != nil || !reflect.DeepEqual(a, b) {
		t.Fatal(b, err)
	}
	for i, m := range b.Members {
		v := send(t, s, b.Request(c, m))
		if v.Replayed != (i == 0) || v.Turn.Key != m.Key || v.Turn.Status != domain.Completed {
			t.Fatal(v)
		}
	}
	if list, e := s.List(ctx); e != nil || len(list) != 3 {
		t.Fatal(list, e)
	}
	if _, e := s.PrepareComparison(ctx, c, []string{"codex", "b/new"}); !errors.Is(e, domain.ErrConflict) {
		t.Fatal(e)
	}
	for _, field := range []string{"base", "body", "permission"} {
		other := c
		switch field {
		case "base":
			other.Base = "main"
		case "body":
			other.Text = "different"
		case "permission":
			other.Permission = policy.Default
		}
		if _, e := s.PrepareComparison(ctx, other, choices); !errors.Is(e, domain.ErrConflict) {
			t.Fatal(e)
		}
	}
	if _, e := s.Send(ctx, c, agent.Hooks{}); !errors.Is(e, domain.ErrConflict) {
		t.Fatal(e)
	}
}

func TestCompareChecksEveryTargetBeforePinning(t *testing.T) {
	ctx := t.Context()
	s, c, choices := testComparison(t)
	s.Workspaces.(*revisions).lookup = func(string, string) (string, error) { t.Fatal("unexpected git work"); return "", nil }
	for _, names := range [][]string{{}, {"a"}, append(choices, "c", "d", "e", "f", "g", "h"), {"a", "missing"}, {"a", "a"}, {"a", ""}, {"a", " /model"}, {"a", "b/"}, {"a", "c/-bad"}, {"a", "b/  "}} {
		if _, err := s.PrepareComparison(ctx, c, names); err == nil {
			t.Fatal(names)
		}
	}
	for _, alter := range []func(*usecase.Submit){
		func(c *usecase.Submit) { c.Thread = "t" }, func(c *usecase.Submit) { c.Parent = "x" }, func(c *usecase.Submit) { c.Scratch = true }, func(c *usecase.Submit) { c.Branch = "main" }, func(c *usecase.Submit) { c.Model = "foo" }, func(c *usecase.Submit) { c.Provider = "a" }, func(c *usecase.Submit) { c.Delegate = true }, func(c *usecase.Submit) { c.Key = strings.Repeat("q", 127) }, func(c *usecase.Submit) { c.Key = "bad/key" }, func(c *usecase.Submit) { c.Permission = policy.Auto }, func(c *usecase.Submit) { c.Plan = true; c.Permission = policy.Default },
	} {
		x := c
		alter(&x)
		if _, err := s.PrepareComparison(ctx, x, choices); err == nil {
			t.Fatal(x)
		}
	}
	plan := c
	plan.Plan = true
	if _, e := s.PrepareComparison(ctx, plan, []string{"a", "unsupported"}); !errors.Is(e, usecase.ErrPlanUnavailable) {
		t.Fatal(e)
	}
	s.Installed = func(name string) bool { return name == "a" }
	if _, e := s.PrepareComparison(ctx, c, choices); !errors.Is(e, agent.ErrNotInstalled) {
		t.Fatal(e)
	}
	s.Settings = func() (domain.Settings, error) {
		off := false
		return domain.Settings{Defaults: domain.Preferences{Providers: map[string]domain.ProviderPreferences{"pi": {Enabled: &off}}}}, nil
	}
	if _, e := s.PrepareComparison(ctx, c, []string{"a", "pi"}); !errors.Is(e, usecase.ErrProviderDisabled) {
		t.Fatal(e)
	}
	s.Workspaces = &testWork{}
	if _, e := s.PrepareComparison(ctx, c, choices); e == nil {
		t.Fatal("missing Git reader")
	}
}

func TestCompareReceiptAndStorageFailure(t *testing.T) {
	ctx := t.Context()
	s, c, choices := testComparison(t)
	for name, n := range map[string]int{"receipt": 5, "thread": 3, "queued": 3, "insert": 1} {
		for i := 1; i <= n; i++ {
			if _, e := inject(s, name, i).PrepareComparison(ctx, c, choices); !errors.Is(e, errStorage) {
				t.Fatal(name, i, e)
			}
		}
	}
	c.Base = "feature"
	for _, failure := range []error{nil, errStorage} {
		s.Workspaces.(*revisions).lookup = func(_, name string) (string, error) {
			if name != "feature" {
				t.Fatal(name)
			}
			return "", failure
		}
		if _, e := s.PrepareComparison(ctx, c, choices); e == nil {
			t.Fatal("empty base")
		}
	}
	s, c, choices = testComparison(t)
	send(t, s, first("compare-3"))
	if _, e := s.PrepareComparison(ctx, c, choices); !errors.Is(e, domain.ErrConflict) {
		t.Fatal(e)
	}
	s, c, choices = testComparison(t)
	send(t, s, first("root"))
	queueItems(t, s, "compare-2")
	if _, e := s.PrepareComparison(ctx, c, choices); !errors.Is(e, domain.ErrConflict) {
		t.Fatal(e)
	}
}

func TestConcurrentComparisonPinsOneRevision(t *testing.T) {
	synctest.Test(t, concurrentComparisonPinsOneRevision)
}

func concurrentComparisonPinsOneRevision(t *testing.T) {
	s, c, choices := testComparison(t)
	c.Plan = true
	c.Key = strings.Repeat("a", 126)
	choices = append(choices, "c", "d", "e", "f", "g")
	ctx := t.Context()
	arrived := make(chan bool, 2)
	goOn := make(chan bool)
	var mu sync.Mutex
	n := 0
	s.Workspaces.(*revisions).lookup = func(_, ref string) (string, error) {
		mu.Lock()
		i := n
		n++
		mu.Unlock()
		arrived <- true
		<-goOn
		return []string{"base-1", "base-2"}[i], nil
	}
	outputs := make(chan usecase.Comparison, 2)
	for range 2 {
		go func() {
			v, err := s.PrepareComparison(ctx, c, choices)
			if err != nil {
				t.Error(err)
			}
			outputs <- v
		}()
	}
	// A validation failure may return before either Git lookup starts.
	// Release both workers before checking assertions, even on that path.
	synctest.Wait()
	ready := len(arrived)
	close(goOn)
	a, b := <-outputs, <-outputs
	if ready != 2 {
		t.Fatal("concurrent base lookups", ready)
	}
	if a.Base == "" || !reflect.DeepEqual(a, b) || len(a.Members) != 8 {
		t.Fatal(a, b)
	}
	if v := a.Request(c, a.Members[0]); !v.Plan || v.Permission != "" || v.Model != "Default" || v.Base != a.Base || len(v.Key) != 128 {
		t.Fatal(v)
	}
}

func TestComparisonDoesNotResolveABlankModelAsDefault(t *testing.T) {
	s, c, _ := testComparison(t)
	s.Agents = registryFunc(func(p, m string) (agent.Connection, error) {
		t.Fatal("empty model was passed to the registry", p, m)
		return agent.Connection{}, nil
	})
	for _, suffix := range []string{"", " ", "\t", "\u3000"} {
		if _, err := s.PrepareComparison(t.Context(), c, []string{"codex/" + suffix, "pi"}); err == nil {
			t.Fatal(suffix)
		}
	}
}
