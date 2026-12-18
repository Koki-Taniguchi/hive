package usecase

import (
	"errors"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/catalog"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

func TestParentRecheckDistinguishesActiveDelegationAndFrozenFork(t *testing.T) {
	stored := domain.Thread{ID: "p", Active: "run", Epoch: 2, Project: "/repo", Head: 10}
	denied := ErrChanged
	broken := errors.New("unreadable")
	for _, tc := range []struct {
		name       string
		delegation bool
		edit       func(*parentReader)
		want       error
	}{
		{"unchanged", true, func(*parentReader) {}, nil},
		{"retired", true, func(r *parentReader) { r.parent.Active = "" }, denied},
		{"replaced", true, func(r *parentReader) { r.parent.Active = "other" }, denied},
		{"advanced", false, func(r *parentReader) { r.parent.Active = "other"; r.parent.Head++ }, nil},
		{"error", false, func(r *parentReader) { r.err = broken }, broken},
		{"missing", false, func(r *parentReader) { r.found = false }, denied},
		{"another_thread", false, func(r *parentReader) { r.parent.ID = "other" }, denied},
		{"moved", false, func(r *parentReader) { r.parent.Project = "/other" }, denied},
		{"cleared", false, func(r *parentReader) { r.parent.Epoch++ }, denied},
		{"archived", false, func(r *parentReader) { r.parent.Layout.Section = catalog.Archived }, denied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := dispatch{parent: stored}
			if tc.delegation {
				d.origin = domain.Effect{Thread: "p", Key: "run"}
			}
			reader := parentReader{parent: stored, found: true}
			tc.edit(&reader)
			if err := d.recheckParent(t.Context(), tx.ReadOnly{}, reader); !errors.Is(err, tc.want) {
				t.Fatal(err, tc.want)
			}
		})
	}
}

func TestSelectRouteAccountsForFullPromptBytesAtTheWindowBoundary(t *testing.T) {
	c := Submit{Text: "あい"}
	at := policy.Anchor{Target: policy.Target{Provider: "codex", Model: "one"}, Head: 1}
	// A 64,000-token window leaves 48,000 after the output reserve.
	prev := policy.Session{ID: "cached", At: at, Window: 64000}
	for _, tc := range []struct {
		used                   int
		resume, compact, force bool
		want                   policy.Route
	}{
		{47993, true, false, false, policy.Resume},
		{47994, true, false, false, policy.Resume},
		{47995, true, false, false, policy.Handoff},
		{0, true, false, true, policy.Handoff},
		{0, false, false, false, policy.Handoff},
		{0, true, true, false, policy.Handoff},
	} {
		prev.Used, c.ForceHandoff = tc.used, tc.force
		got, w := c.selectRoute(at, prev, tc.resume, tc.compact)
		if got != tc.want || w != 64000 {
			t.Fatal(tc, got, w)
		}
	}
	prev.At.Target.Model = "other"
	if got, w := c.selectRoute(at, prev, true, false); got != policy.Handoff || w != 0 {
		t.Fatal(got, w)
	}
}

func TestFirstTurnOfAForkUsesTheInheritedContext(t *testing.T) {
	at := policy.Anchor{}
	for _, tc := range []struct {
		prefix string
		want   policy.Route
	}{{"", policy.Fresh}, {"point", policy.Handoff}} {
		at.Prefix = tc.prefix
		if got, _ := (Submit{}).selectRoute(at, policy.Session{}, false, false); got != tc.want {
			t.Fatal(tc, got)
		}
	}
}

func TestBuildContextDropsSourceDataOnEveryExit(t *testing.T) {
	target := policy.Target{Provider: "codex", Profile: "profile", Model: "model"}
	capacity := func(name string, n int64) domain.Turn {
		v := domain.Turn{Key: "previous", At: policy.Anchor{Target: target}, Prompt: "ask", Reply: agent.Result{Text: "reply", Usage: agent.Usage{Capacity: &n}}}
		v.At.Target.Profile = name
		return v
	}
	for _, tc := range []struct {
		name            string
		ephemeral       bool
		resume, compact string
		want            int
		err             error
	}{
		{"ephemeral", true, "", "", 32000, nil},
		{"resumable", false, "", "", 64000, nil},
		{"cached", false, "cached", "", 64000, nil},
		{"missing_boundary", true, "", "missing", 32000, domain.ErrStale},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := dispatch{
				window: 64000, connection: agent.Connection{Target: target}, before: domain.Thread{CompactedThrough: tc.compact},
				request: agent.Request{Prompt: "next", Ephemeral: tc.ephemeral, ResumeID: tc.resume},
				notes:   map[string]string{"rule": "one"}, global: map[string]string{"rule": "two"},
				past: []domain.Turn{capacity("profile", 128000), capacity("profile", 32000), capacity("different", 99000), capacity("profile", 0)},
			}
			err := d.buildContext(Submit{})
			if !errors.Is(err, tc.err) || d.window != tc.want || d.notes != nil || d.global != nil || d.past != nil {
				t.Fatal(err, d.window, d.notes, d.global, d.past)
			}
			if (d.request.Context != "") != (tc.err == nil && tc.resume == "") {
				t.Fatal(d.request.Context)
			}
			if d.outcome.Turn.UserInstructions || d.outcome.Turn.ProjectInstructions {
				t.Fatal("unexpected instructions")
			}
		})
	}
}
