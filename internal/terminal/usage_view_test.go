package terminal

import (
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestRefreshOutcomesExposeOnlyProfilePrefix(t *testing.T) {
	for state, message := range map[string]string{
		"updated":              "quota updated",
		"unavailable":          "fetch failed (check login status or network)",
		"no_data":              "no quota data in response",
		"unsupported":          "provider does not support quota fetch",
		"busy":                 "provider update in progress",
		"not_installed":        "provider CLI not installed",
		"unknown\nraw details": "quota fetch status unknown",
		"":                     "quota not fetched",
	} {
		t.Run(state, func(t *testing.T) {
			var out strings.Builder
			(Client{Out: &out}).render(host.Usage, host.Response{Usage: []usecase.Observation{
				{Target: policy.Target{Provider: "codex", Model: "selected", Profile: "12345678private"}, Check: state},
			}}, "")
			if out.String() != "codex/selected  [12345678]\n  "+message+"\n" {
				t.Fatal(out.String())
			}
		})
	}
}

func TestUsageWindowAtResetAndAtCapacity(t *testing.T) {
	var b strings.Builder
	now := time.Unix(10_000, 0).Local()
	future, past := now.Add(time.Second), now.Add(-time.Second)
	stamp := now.Format(time.RFC3339)
	v := usecase.Observation{Target: policy.Target{Provider: "pi", Model: "alias"}, Thread: "th", Ended: now, LimitsAt: now, AccountAt: now,
		Usage: agent.Usage{Model: "actual", Tokens: new(int64(0)), Context: new(int64(4)), Capacity: new(int64(100)),
			Limit: &agent.StopLimit{Kind: agent.SpendLimit, Windows: []agent.LimitWindow{{Name: "budget", ResetsAt: &past}}},
			Limits: []agent.Quota{{Name: "week", UsedPercent: 99, ResetsAt: &future}, {Name: "full", UsedPercent: 100},
				{Name: "expired", UsedPercent: 101, ResetsAt: &now}},
		}}
	renderUsage(&b, v, now)
	want := "pi/actual  [th]  " + stamp + "\n" +
		"  turn 0  session ?  context 4/100 tokens\n" +
		"  last run  usage limit reached (spend limit)\n" +
		"  window  budget  resets " + past.Format(time.RFC3339) + "\n" +
		"  plan " + stamp + "\n" +
		"  week  used 99.0%  left 1.0%  resets " + future.Format(time.RFC3339) + " (in <1m)\n" +
		"  full  used 100.0%  left 0.0%  resets unknown (limit reached)\n" +
		"  expired  used 101.0%  left 0.0%  resets " + stamp + " (past reset time; refresh to update)\n"
	if b.String() != want {
		t.Fatalf("got %q want %q", b.String(), want)
	}
	b.Reset()
	v.Check = "unavailable"
	renderUsage(&b, v, now)
	includes(t, b.String(), "fetch failed", "quota fetched "+stamp)
}

func TestLimitMessageSupersedesProviderFailure(t *testing.T) {
	var out strings.Builder
	turn := domain.Turn{Failure: "sensitive"}
	turn.Reply.Usage.Limit = &agent.StopLimit{Kind: agent.RateLimit}
	renderFailure(&out, turn)
	if out.String() != "usage limit reached (rate limit)\n  reset time unknown\n" {
		t.Fatal(out.String())
	}
}
