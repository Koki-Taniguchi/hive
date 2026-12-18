package terminal

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestComparisonRejectsMixedOrUnrelatedResponses(t *testing.T) {
	m := usecase.Member{Key: "group-1", Provider: "pi", Model: "m"}
	turn := displayedTurn()
	turn.Key, turn.At.Thread = m.Key, m.Key
	out := &usecase.Outcome{Turn: turn}
	accepted := &domain.Effect{Thread: m.Key, Key: m.Key}
	pending := turn
	pending.Status = domain.Running
	replay := &usecase.Outcome{Turn: pending, Replayed: true}
	if got := memberResult(m, false, host.Response{Outcome: replay}, nil); got.Failure != "" || got.Outcome != replay {
		t.Fatal(got)
	}
	if got := memberResult(m, false, host.Response{Accepted: accepted}, nil); got.Failure == "" {
		t.Fatal("accepted receipt for a foreground comparison")
	}
	other := turn
	other.At.Thread = "other"
	for _, r := range []host.Response{
		{}, {Outcome: out, Accepted: accepted},
		{Outcome: &usecase.Outcome{Turn: other}},
		{Outcome: &usecase.Outcome{Turn: pending}},
		{Accepted: &domain.Effect{Thread: "elsewhere", Key: m.Key}},
		{Accepted: &domain.Effect{Thread: m.Key, Key: "elsewhere"}},
	} {
		got := memberResult(m, true, r, nil)
		if got.Member != m || got.Outcome != nil || got.Accepted != nil || got.Failure == "" {
			t.Fatal(got)
		}
	}
	for _, r := range []host.Response{{Outcome: out}, {Accepted: accepted}} {
		got := memberResult(m, true, r, nil)
		if got.Member != m || got.Outcome != r.Outcome || got.Accepted != r.Accepted || got.Failure != "" {
			t.Fatal(got)
		}
		for msg, want := range map[string]string{"": "execution failed", "offline": "offline"} {
			bad := memberResult(m, true, r, errors.New(msg))
			if bad.Member != m || bad.Outcome != nil || bad.Accepted != nil || bad.Failure != want {
				t.Fatal(bad)
			}
		}
	}
}

func TestComparisonFailureOverridesInterruptionInAnyOrder(t *testing.T) {
	interrupted := comparisonMember{Outcome: &usecase.Outcome{Turn: domain.Turn{Status: domain.Interrupted}}}
	for _, tc := range []struct {
		member comparisonMember
		want   int
	}{
		{comparisonMember{Accepted: &domain.Effect{}}, 130},
		{comparisonMember{Outcome: &usecase.Outcome{Turn: domain.Turn{Status: domain.Completed}}}, 130},
		{interrupted, 130},
		{comparisonMember{Outcome: &usecase.Outcome{Turn: domain.Turn{Status: domain.Failed}}}, 1},
		{comparisonMember{Failure: "offline"}, 1},
	} {
		for _, group := range [][]comparisonMember{{tc.member, interrupted}, {interrupted, tc.member}} {
			if got := (comparisonResult{Members: group}).exitCode(); got != tc.want {
				t.Fatal(tc, got)
			}
		}
	}
}

func TestComparisonProgressAndErrorsDoNotCorruptFollowingAnswers(t *testing.T) {
	if _, _, err := singleTarget("pi/   ", ""); err == nil {
		t.Fatal("empty model")
	}
	for _, mode := range []string{"none", "final", "failures"} {
		t.Run(mode, func(t *testing.T) {
			var out, log strings.Builder
			api := fakeAPI(func(_ context.Context, q host.Request, h host.Events) (host.Response, error) {
				if q.Op == host.Compare {
					return host.Response{Comparison: &usecase.Comparison{Key: "g", Base: "base", Members: []usecase.Member{
						{Key: "g-1", Provider: "claude", Model: "opus"}, {Key: "g-2", Provider: "pi", Model: "fast"},
					}}}, nil
				}
				if (h.Activity != nil) != (mode == "failures") || h.Details {
					t.Error("unexpected live events", h)
				}
				if h.Activity != nil {
					h.Activity(activity.Event{Item: activity.Item{Kind: activity.Command, State: activity.Completed}})
				}
				if q.Submit.Provider == "claude" {
					return host.Response{}, errors.New("lost\x1b")
				}
				turn := displayedTurn()
				turn.At.Thread, turn.Key = q.Submit.Key, q.Submit.Key
				return host.Response{Outcome: &usecase.Outcome{Turn: turn}}, nil
			})
			c := Client{Out: &out, Err: &log, API: api, Activity: mode}
			q := host.Request{Op: host.Compare, Submit: usecase.Submit{Key: "g"}, Choices: []string{"claude", "pi"}}
			code, err := c.compare(t.Context(), q, false)
			expected := "[g-2] pi/fast\n途中\n回答\n"
			if mode == "final" {
				expected = "[g-2] pi/fast\n回答\n"
			}
			if err != nil || code != 1 || out.String() != expected || !strings.HasPrefix(log.String(), "Compare g  base base  (2 targets)\n[g-1] lost�\n[g-2] completed") {
				t.Fatal(code, err, out.String(), log.String())
			}
		})
	}
}
