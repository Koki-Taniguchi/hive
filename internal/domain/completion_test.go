package domain

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/catalog"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

func reservation() (Thread, Turn) {
	th := Thread{ID: "thread", Project: "/project", Epoch: 4, Head: 6, Workspace: Workspace{Directory: "/tree", Base: "HEAD"}, Active: "run"}
	at := th.Anchor(policy.Target{Provider: "a"}, 3)
	at.Permission = policy.Auto
	th.Target, th.Permission = at.Target, at.Permission
	th.Head++
	return th, Turn{Key: "run", At: at, Status: Completed, GrantHash: "running only"}
}

func TestWithResultClassifiesWrappedErrorsAndDropsTemporaryIDs(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want Status
	}{
		{nil, Completed}, {errors.New("failed"), Failed},
		{fmt.Errorf("subprocess: %w", context.Canceled), Interrupted},
		{fmt.Errorf("subprocess: %w", context.DeadlineExceeded), Interrupted},
	} {
		for _, temp := range []bool{true, false} {
			r := agent.Result{Text: "partial", Session: "remote"}
			t0 := Turn{Status: Running, Key: "k"}
			out := t0.WithResult(r, tc.err, temp)
			wantSession, wantFailure := "remote", ""
			if temp {
				wantSession = ""
			}
			if tc.err != nil {
				wantFailure = tc.err.Error()
			}
			if out.Key != "k" || out.Status != tc.want || out.Failure != wantFailure || out.Reply.Text != "partial" || out.Reply.Session != wantSession {
				t.Error(tc, temp, out)
			}
		}
	}
}

func TestFinishRequiresExactlyTheReservedTurn(t *testing.T) {
	for name, change := range map[string]func(*Thread, *Turn){
		"blank":         func(th *Thread, v *Turn) { th.Active = ""; v.Key = "" },
		"other-active":  func(th *Thread, v *Turn) { th.Active = "other" },
		"thread":        func(th *Thread, v *Turn) { th.ID = "other" },
		"epoch":         func(th *Thread, v *Turn) { th.Epoch++ },
		"previous-head": func(th *Thread, v *Turn) { th.Head-- },
		"next-head":     func(th *Thread, v *Turn) { th.Head++ },
		"moved":         func(th *Thread, v *Turn) { th.Project = "/other" },
		"checkout":      func(th *Thread, v *Turn) { th.Workspace.Directory = "/other" },
		"provider":      func(th *Thread, v *Turn) { v.At.Target.Provider = "pi" },
		"profile":       func(th *Thread, v *Turn) { v.At.Target.Profile = "elsewhere" },
		"model":         func(th *Thread, v *Turn) { th.Target.Model = "other" },
		"permission":    func(th *Thread, v *Turn) { v.At.Permission = policy.Bypass },
		"plan":          func(th *Thread, v *Turn) { th.Plan = true },
		"prefix":        func(th *Thread, v *Turn) { v.At.Prefix = "other" },
		"running":       func(th *Thread, v *Turn) { v.Status = Running },
		"unset":         func(th *Thread, v *Turn) { v.Status = "" },
	} {
		t.Run(name, func(t *testing.T) {
			th, v := reservation()
			change(&th, &v)
			c, err := th.Finish(v, time.Unix(7, 0))
			if !errors.Is(err, ErrStale) || c.Turn.Key != "" || c.Thread.ID != "" {
				t.Fatal(c, err)
			}
		})
	}
}

func TestFinishClearsOnlyLiveStateAndResolvesPendingSteers(t *testing.T) {
	th, turn := reservation()
	th.Layout.Position = catalog.Position{Pinned: true, Section: catalog.Snoozed}
	th.LimitedBy = "old"
	turn.Steers = []Steer{{Key: "a", Delivery: agent.Accepted}, {Key: "b", Delivery: agent.Pending}, {Key: "c", Delivery: agent.Rejected}}
	end := time.Date(2026, 1, 2, 3, 4, 5, 0, time.FixedZone("JST", 9*3600))
	got, err := th.Finish(turn, end)
	if err != nil {
		t.Fatal(err)
	}
	want := th
	want.Layout = catalog.Layout{Pinned: true}
	want.Updated, want.Active, want.Permission, want.LimitedBy = end.UTC(), "", policy.Auto, ""
	if got.Thread != want || got.Turn.Ended != want.Updated || got.Turn.GrantHash != "" || got.Turn.Key != "run" || got.Turn.At != turn.At {
		t.Fatal(got, want)
	}
	if turn.Steers[1].Delivery != agent.Pending || !slices.Equal(got.Turn.Steers, []Steer{{Key: "a", Delivery: agent.Accepted}, {Key: "b", Delivery: agent.Unknown}, {Key: "c", Delivery: agent.Rejected}}) {
		t.Fatal(turn.Steers, got.Turn.Steers)
	}
}

func TestFinishKeepsArchivedSectionAndWakesActiveLayout(t *testing.T) {
	end := time.Unix(7, 0).UTC()
	for _, tc := range []struct {
		name   string
		before catalog.Layout
		want   catalog.Layout
	}{
		{
			name:   "archived",
			before: catalog.Layout{Position: catalog.Position{Pinned: true, Section: catalog.Archived}, Previous: catalog.Position{Section: catalog.Active}, UndoUntil: end},
			want:   catalog.Layout{Position: catalog.Position{Pinned: true, Section: catalog.Archived}, Previous: catalog.Position{Section: catalog.Active}, UndoUntil: end},
		},
		{
			name:   "active-with-undo",
			before: catalog.Layout{Position: catalog.Position{Pinned: true, Section: catalog.Active}, Previous: catalog.Position{Section: catalog.Snoozed}, UndoUntil: end},
			want:   catalog.Layout{Position: catalog.Position{Pinned: true}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			th, turn := reservation()
			th.Layout = tc.before
			got, err := th.Finish(turn, end)
			if err != nil || got.Thread.Layout != tc.want {
				t.Fatalf("got (%+v, %v), want %+v", got.Thread.Layout, err, tc.want)
			}
		})
	}
}

func TestFinishDoesNotCarryPermissionIntoAnotherTurn(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status Status
		mode   policy.Permission
		queued bool
		want   policy.Permission
	}{
		{"completed", Completed, policy.Auto, false, policy.Auto},
		{"failed", Failed, policy.Auto, false, ""},
		{"interrupted", Interrupted, policy.Auto, false, ""},
		{"queued", Completed, policy.Auto, true, ""},
		{"one-off", Completed, policy.Bypass, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			th, turn := reservation()
			th.Permission, turn.At.Permission = tc.mode, tc.mode
			turn.Status, turn.Queued = tc.status, tc.queued
			done, err := th.Finish(turn, time.Unix(7, 0))
			if err != nil || done.Thread.Permission != tc.want || done.Turn.At.Permission != tc.mode {
				t.Fatal(done, err)
			}
		})
	}
}

func TestFinishPinsOnlyAnUnresolvedWorktreeBase(t *testing.T) {
	for _, tc := range []struct{ initial, actual, want string }{
		{"HEAD", "oid", "oid"}, {"HEAD", "", "HEAD"}, {"", "", ""}, {"", "oid", ""}, {"main", "oid", "main"},
	} {
		th, v := reservation()
		th.Workspace.Base, v.Before.Head = tc.initial, tc.actual
		got, err := th.Finish(v, time.Unix(7, 0))
		if err != nil || got.Thread.Workspace.Base != tc.want {
			t.Fatal(tc, got, err)
		}
	}
}

func TestOnlyAReportedFailureCanSetAStopLimit(t *testing.T) {
	for _, status := range []Status{Completed, Failed, Interrupted} {
		for _, limit := range []*agent.StopLimit{nil, {Kind: agent.UsageLimit}} {
			th, v := reservation()
			v.Status = status
			v.Reply.Usage.Limit = limit
			done, err := th.Finish(v, time.Unix(7, 0))
			if err != nil {
				t.Fatal(err)
			}
			if status == Failed && limit != nil {
				if done.Thread.LimitedBy != v.Key || done.Turn.Reply.Usage.Limit != limit {
					t.Fatal(done)
				}
			} else if done.Thread.LimitedBy != "" || done.Turn.Reply.Usage.Limit != nil {
				t.Fatal(done)
			}
		}
	}
}

func TestOnlyCompletedResumableRunsProduceCheckpoints(t *testing.T) {
	for _, tc := range []struct {
		status  Status
		session string
		ok      bool
	}{
		{Completed, "native", true}, {Completed, "", false}, {Interrupted, "stopped", false}, {Failed, "failed", false},
	} {
		th, v := reservation()
		v.Status, v.Reply.Session = tc.status, tc.session
		c, err := th.Finish(v, time.Unix(7, 0))
		if err != nil {
			t.Fatal(err)
		}
		got, ok := c.Session()
		var want policy.Session
		if tc.ok {
			want.ID, want.At = "native", v.At
			want.At.Head = 7
		}
		if ok != tc.ok || got != want {
			t.Fatal(tc, ok, got, want)
		}
	}
}

func TestSessionClampsContextToTheReportedWindow(t *testing.T) {
	for _, tc := range []struct {
		used int64
		want int
	}{{-1, 0}, {0, 0}, {1, 1}, {20, 20}, {100, 100}, {101, 100}} {
		c := Completion{Turn: Turn{Status: Completed, Reply: agent.Result{Session: "s"}}}
		n := int64(100)
		c.Turn.Reply.Usage = agent.Usage{Capacity: &n, Context: &tc.used}
		checkpoint, ok := c.Session()
		if !ok || checkpoint.Window != 100 || checkpoint.Used != tc.want {
			t.Fatal(tc, checkpoint)
		}
	}
}

func TestFinishedStates(t *testing.T) {
	for status, want := range map[Status]bool{Running: false, Completed: true, Failed: true, Interrupted: true, "": false, "unknown": false} {
		if status.Finished() != want {
			t.Fatal(status)
		}
	}
}
