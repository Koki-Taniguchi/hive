package usecase_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/testprop"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// This model only remembers the previous completed turn in each thread.
// A stale native cache must never replace the latest canonical prefix.
func TestSessionSequenceProperty(t *testing.T) {
	ctx := t.Context()
	type model struct {
		id, provider, session string
		epoch, head           uint64
		memory                uint64
	}
	property := func(seed int64) bool {
		fixture := newStore(t)
		rng := rand.New(rand.NewSource(seed))
		live := [3]model{}
		var revision uint64
		var last agent.Request
		var calls int
		var fail bool
		driver := runFunc(func(ctx context.Context, r agent.Request, _ agent.Hooks) (agent.Result, error) {
			last = r
			calls++
			if fail {
				return agent.Result{Text: "partial-" + r.Key, Session: "unusable"}, errors.New("failed")
			}
			return agent.Result{Text: "ok-" + r.Key, Session: "s-" + r.Key}, nil
		})
		var s *usecase.Service
		reopen := func() {
			s = open(t, fixture, driver)
			if err := s.Recover(ctx); err != nil {
				t.Fatal(err)
			}
		}
		reopen()
		for n := range 18 {
			if n == 9 {
				reopen()
			}
			v := &live[rng.Intn(len(live))]
			if v.id != "" && rng.Intn(6) == 0 {
				if err := s.Clear(ctx, v.id); err != nil {
					t.Fatal(err)
				}
				v.epoch++
				v.head = 0
				v.session = ""
			}
			if rng.Intn(5) == 0 {
				revision++
				text := fmt.Sprintf("note-%d", revision)
				if err := s.EditNote(ctx, "/project", "memo", &text); err != nil {
					t.Fatal(err)
				}
			}
			p := []string{"a", "b"}[rng.Intn(2)]
			key := fmt.Sprintf("k-%02d", n)
			c := usecase.Submit{Thread: v.id, Key: key, Text: key, Provider: p, IncludeMemory: rng.Intn(2) == 0, ForceHandoff: rng.Intn(9) == 0}
			if v.id == "" {
				c.Project = "/project"
				v.id = key
				v.epoch = 1
			}
			var mem uint64
			if c.IncludeMemory {
				mem = revision
			}
			route, wantID := policy.Handoff, ""
			if v.head == 0 {
				route = policy.Fresh
			} else if !c.ForceHandoff && p == v.provider && v.session != "" && v.memory == mem {
				route, wantID = policy.Resume, v.session
			}
			fail = rng.Intn(5) == 0
			out := send(t, s, c)
			x := out.Turn
			if x.Route != route || x.At.Epoch != v.epoch || x.At.Head != v.head || x.At.Memory != mem || last.ResumeID != wantID || last.Key != c.Key || x.At.Thread != v.id || last.Prompt != key {
				t.Logf("step %d model=%+v expected %s %q got %+v %+v", n, v, route, wantID, x, last)
				return false
			}
			if route == policy.Resume && last.Context != "" || route == policy.Handoff && last.Context == "" || mem == 0 && strings.Contains(last.Context, "note-") {
				return false
			}
			if (x.Status == domain.Failed) != fail {
				return false
			}
			v.provider, v.session, v.memory = p, "s-"+key, mem
			if fail {
				v.session = ""
			}
			v.head++
			count := calls
			again := send(t, s, c)
			if !again.Replayed || again.Turn.Key != key || again.Turn.Status != x.Status || calls != count {
				return false
			}
		}
		for _, v := range live {
			if v.id == "" {
				continue
			}
			line, err := s.Show(ctx, v.id)
			if err != nil || line.Thread.Active != "" || line.Thread.Head != v.head || line.Thread.Epoch != v.epoch {
				return false
			}
			for _, x := range line.Turns {
				if x.At.Thread != v.id || x.Status == domain.Running {
					return false
				}
			}
		}
		return calls == 18
	}
	sequences := 12
	if testing.Short() {
		sequences = 2
	}
	testprop.Config{Cases: sequences, Seed: 2026}.Check(t, property)
}

func TestWindowAndExplicitHandoff(t *testing.T) {
	var last agent.Request
	n, cap := int64(5000), int64(10000)
	s := open(t, newStore(t), func(_ context.Context, r agent.Request, _ agent.Hooks) (agent.Result, error) {
		last = r
		return agent.Result{Session: "s", Text: "answer", Usage: agent.Usage{Capacity: &cap, Context: &n}}, nil
	})
	send(t, s, first("a"))
	n = 100
	c := usecase.Submit{Thread: "a", Text: "follow", Key: "b"}
	if x := send(t, s, c); x.Turn.Route != policy.Handoff || last.ResumeID != "" || !strings.Contains(last.Context, "alpha") {
		t.Fatal(x, last)
	}
	c.Key = "c"
	if x := send(t, s, c); x.Turn.Route != policy.Resume || last.ResumeID != "s" {
		t.Fatal(x, last)
	}
	c.Key, c.ForceHandoff = "d", true
	if x := send(t, s, c); x.Turn.Route != policy.Handoff || last.ResumeID != "" || !strings.Contains(last.Context, "follow") {
		t.Fatal(x, last)
	}
	for _, budget := range []int{-1, 1000, 1023, 64001} {
		c.Key, c.HistoryBudget = "e", budget
		if _, err := s.Send(t.Context(), c, agent.Hooks{}); err == nil {
			t.Fatal("bad history budget", budget)
		}
	}
}

type temporaryDriver struct{ runFunc }

func (d temporaryDriver) Resolve(p, m string) (agent.Connection, error) {
	conn, err := d.runFunc.Resolve(p, m)
	conn.Resumable = false
	return conn, err
}
func TestTemporaryTurnsIgnoreLegacySessionAndLearnCapacity(t *testing.T) {
	fixture := newStore(t)
	old := open(t, fixture, func(context.Context, agent.Request, agent.Hooks) (agent.Result, error) {
		return agent.Result{Session: "legacy", Text: "previous reply"}, nil
	})
	send(t, old, first("old"))
	calls := 0
	capacity := int64(3000)
	d := temporaryDriver{func(_ context.Context, r agent.Request, _ agent.Hooks) (agent.Result, error) {
		if r.ResumeID != "" || !r.Ephemeral || !strings.Contains(r.Context, "previous reply") {
			t.Fatal(r)
		}
		calls++
		return agent.Result{Text: "new reply", Session: "must not escape", Usage: agent.Usage{Capacity: &capacity}}, nil
	}}
	s := open(t, fixture, d.runFunc)
	s.Agents = d
	s.Sessions = nil // even old checkpoints must remain untouched
	q := usecase.Submit{Key: "new", Thread: "old", Text: "reopen"}
	if v := send(t, s, q); v.Turn.Route != policy.Handoff || v.Turn.Reply.Session != "" {
		t.Fatal(v)
	}
	if v := send(t, s, q); !v.Replayed || v.Turn.Reply.Session != "" {
		t.Fatal(v)
	}
	q.Key, q.Text = "oversized", strings.Repeat("x", 1600)
	if _, err := s.Send(t.Context(), q, agent.Hooks{}); err == nil || calls != 1 {
		t.Fatal(err, calls)
	}
	q.Key, q.Model = "another", "different"
	if v := send(t, s, q); v.Turn.Route != policy.Handoff || calls != 2 {
		t.Fatal(v, calls)
	}
}
