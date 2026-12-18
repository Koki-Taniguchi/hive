package terminal

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func selectedRun() (domain.Thread, domain.Turn) {
	th := domain.Thread{ID: "t", Project: testProject, Active: "key", Epoch: 2, Head: 4, Permission: policy.Auto, Target: policy.Target{Provider: "codex"}}
	th.Workspace = domain.Workspace{Directory: "/checkout", Branch: "feature", Base: "HEAD"}
	v := domain.Turn{Key: th.Active, Status: domain.Failed, At: th.Anchor(th.Target, 0), Ended: time.Unix(100, 0).UTC()}
	v.At.Head--
	v.At.Permission = th.Permission
	v.Before.Head = "snapshot"
	v.Reply.Usage.Limit = &agent.StopLimit{Kind: agent.SessionBudget}
	return th, v
}

func TestResumeCanObserveCompletionWhilePickingOrFollowing(t *testing.T) {
	for _, stage := range []string{"before", "while_fetching", "after"} {
		th, v := selectedRun()
		want := th
		want.Active, want.Permission, want.LimitedBy, want.Updated = "", "", v.Key, v.Ended
		want.Workspace.Base = v.Before.Head
		var out strings.Builder
		c := Client{Out: &out, Err: &out, API: fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
			switch q.Op {
			case host.Context:
				if stage == "before" {
					return host.Response{Timeline: &usecase.Timeline{Thread: want, Turns: []domain.Turn{v}}}, nil
				}
				p := v
				if stage == "after" {
					p.Status = domain.Running
				}
				p.Prompt = "work"
				return host.Response{Timeline: &usecase.Timeline{Thread: th}, Pending: &p}, nil
			case host.Follow:
				if stage == "before" || q.Thread != th.ID || q.Key != th.Active {
					t.Fatal(stage, q)
				}
				return host.Response{Outcome: &usecase.Outcome{Turn: v}}, nil
			}
			t.Fatal(q.Op)
			return host.Response{}, nil
		})}
		got, err := c.openSelected(t.Context(), th)
		if err != nil || got != want || strings.Contains(out.String(), "Following active run") != (stage != "before") {
			t.Errorf("%s: active=%q limited_by=%q base=%q err=%v", stage, got.Active, got.LimitedBy, got.Workspace.Base, err)
		}
	}
}

func TestPickerRejectsAConcurrentSuccessorOrAnUnrelatedEdit(t *testing.T) {
	th, v := selectedRun()
	done := th
	done.Active, done.Permission, done.Updated, done.LimitedBy = "", "", v.Ended, v.Key
	done.Workspace.Base = v.Before.Head
	for _, change := range []func(*domain.Thread){
		func(t *domain.Thread) { t.ID = "different" },
		func(t *domain.Thread) { t.Title = "changed" },
		func(t *domain.Thread) { t.Target.Provider = "pi" },
		func(t *domain.Thread) { t.Project = "/elsewhere" },
		func(t *domain.Thread) { t.Workspace.Directory = "/other" },
		func(t *domain.Thread) { t.Head++; t.Active = "later" },
		func(t *domain.Thread) { t.Permission = policy.Bypass },
		func(t *domain.Thread) { t.LimitedBy = "other" },
	} {
		other := done
		change(&other)
		reply := host.Response{Timeline: &usecase.Timeline{Thread: other, Turns: []domain.Turn{v}}}
		if got, err := resolveSelection(th, reply); !errors.Is(err, usecase.ErrChanged) || got != (domain.Thread{}) {
			t.Fatal(got, err)
		}
	}
	foreign := v
	foreign.At.Thread = "another"
	for _, reply := range []host.Response{
		{Timeline: &usecase.Timeline{Turns: []domain.Turn{foreign}}},
		{Timeline: &usecase.Timeline{Thread: done}},
		{Timeline: &usecase.Timeline{Thread: done, Turns: []domain.Turn{v, foreign}}},
		{Timeline: &usecase.Timeline{Thread: done, Turns: []domain.Turn{v}}, Pending: &v},
	} {
		if got, err := resolveSelection(th, reply); !errors.Is(err, usecase.ErrChanged) || got != (domain.Thread{}) {
			t.Fatal(got, err)
		}
	}
}

func TestFollowNeverPresentsAnUnknownOrRunningResult(t *testing.T) {
	th, v := selectedRun()
	for _, bad := range []*usecase.Outcome{
		nil,
		{Turn: domain.Turn{Key: "other", At: v.At, Status: domain.Completed}},
		{Turn: domain.Turn{Key: v.Key, At: v.At, Status: domain.Running}},
		{Turn: domain.Turn{Key: v.Key, At: v.At, Status: "invalid"}},
	} {
		var out strings.Builder
		c := Client{Out: &out, Err: &out, API: fakeAPI(func(context.Context, host.Request, host.Events) (host.Response, error) {
			return host.Response{Outcome: bad}, nil
		})}
		q := host.Request{Op: host.Follow, Thread: th.ID, Key: th.Active}
		for _, machine := range []bool{true, false} {
			got, err := c.call(t.Context(), q, machine, nil)
			if !errors.Is(err, usecase.ErrChanged) || got.Outcome != nil || out.Len() != 0 {
				t.Fatal(got, err, out.String())
			}
		}
	}
}

func TestPendingPromptRequiresTheCurrentReservation(t *testing.T) {
	th, original := selectedRun()
	original.Status = domain.Running
	original.Prompt = "stale prompt"
	for name, change := range map[string]func(*domain.Turn){
		"epoch":    func(p *domain.Turn) { p.At.Epoch++ },
		"head":     func(p *domain.Turn) { p.At.Head++ },
		"project":  func(p *domain.Turn) { p.At.Project = "/other" },
		"checkout": func(p *domain.Turn) { p.At.Directory = "/other" },
		"target":   func(p *domain.Turn) { p.At.Target.Provider = "pi" },
		"mode":     func(p *domain.Turn) { p.At.Permission = policy.Bypass },
		"plan":     func(p *domain.Turn) { p.Plan = true },
		"prefix":   func(p *domain.Turn) { p.At.Prefix = "changed" },
		"status":   func(p *domain.Turn) { p.Status = "unknown" },
	} {
		t.Run(name, func(t *testing.T) {
			p := original
			change(&p)
			var out strings.Builder
			c := Client{Out: &out, Err: &out, API: fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
				if q.Op != host.Context {
					t.Fatalf("followed stale turn after showing %q", out.String())
				}
				return host.Response{Timeline: &usecase.Timeline{Thread: th}, Pending: &p}, nil
			})}
			if got, err := c.openSelected(t.Context(), th); got != (domain.Thread{}) || !errors.Is(err, usecase.ErrChanged) || out.Len() != 0 {
				t.Fatal(got, err, out.String())
			}
		})
	}
}

func TestResumeDoesNotDisplayOrFollowAnUnrelatedRun(t *testing.T) {
	th, v := selectedRun()
	for _, reply := range []host.Response{
		{},
		{Timeline: &usecase.Timeline{Thread: domain.Thread{ID: "different"}}},
		{Timeline: &usecase.Timeline{Thread: th}, Pending: &domain.Turn{Key: v.Key}},
		{Timeline: &usecase.Timeline{Thread: th}, Pending: &domain.Turn{Key: "other", At: v.At}},
	} {
		var out strings.Builder
		c := Client{Out: &out, Err: &out, API: fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
			if q.Op != host.Context || q.Thread != th.ID {
				t.Fatal(q)
			}
			return reply, nil
		})}
		if got, err := c.openSelected(t.Context(), th); got != (domain.Thread{}) || !errors.Is(err, usecase.ErrChanged) || out.Len() != 0 {
			t.Fatal(got, err, out.String())
		}
	}
}
