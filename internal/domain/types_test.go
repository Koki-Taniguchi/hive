package domain

import (
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

func TestAnchorUsesSelectedTarget(t *testing.T) {
	selected := policy.Target{Provider: "a", Model: "m", Profile: "p"}
	old := Thread{ID: "thread", Project: "/one", Target: policy.Target{Provider: "b"}, Epoch: 2, Head: 7}
	if got := old.Anchor(selected, 4); got != (policy.Anchor{Thread: "thread", Project: "/one", Target: selected, Epoch: 2, Head: 7, Memory: 4}) {
		t.Fatal(got)
	}
}

func TestMatchesRequestRequiresBothNonemptyIdentifiers(t *testing.T) {
	for _, tc := range []struct {
		thread, key, id, run string
		want                 bool
	}{
		{"root", "run", "root", "run", true},
		{"root", "run", "root", "other", false},
		{"root", "run", "other", "run", false},
		{"root", "run", "run", "root", false},
		{"", "run", "", "run", false},
		{"root", "", "root", "", false},
		{"", "", "", "", false},
	} {
		v := Turn{Key: tc.key, At: policy.Anchor{Thread: tc.thread}}
		if got := v.MatchesRequest(tc.id, tc.run); got != tc.want {
			t.Fatal(tc, got)
		}
	}
}

func TestNextPermission(t *testing.T) {
	v := Turn{Status: Completed, At: policy.Anchor{Permission: policy.Auto}}
	if v.NextPermission() != policy.Auto {
		t.Fatal(v)
	}
	for _, status := range []Status{Running, Interrupted, Failed, Completed} {
		for _, queued := range []bool{false, true} {
			for _, mode := range []policy.Permission{policy.AcceptEdits, policy.Bypass, ""} {
				v.Status, v.Queued, v.At.Permission = status, queued, mode
				want := policy.Permission("")
				if status == Completed && !queued && mode == policy.AcceptEdits {
					want = mode
				}
				if v.NextPermission() != want {
					t.Fatal(v)
				}
			}
		}
	}
}

func TestQuotaSnapshotValidationAndStorageKeys(t *testing.T) {
	now := time.Unix(42, 0).UTC()
	resets := int64(99)
	allowed := true
	base := QuotaSnapshot{Provider: "agy", Profile: "test", At: now, Value: agent.Allowance{Allowed: &allowed}}

	for _, tc := range []struct {
		name string
		snap QuotaSnapshot
		want bool
	}{
		{"valid-allowed", base, true},
		{"valid-window", QuotaSnapshot{Provider: "agy", Profile: "test", At: now, Value: agent.Allowance{Windows: []agent.Quota{{}}}}, true},
		{"valid-resets", QuotaSnapshot{Provider: "agy", Profile: "test", At: now, Value: agent.Allowance{Resets: &resets}}, true},
		{"valid-control-byte", QuotaSnapshot{Provider: "a\x01b", Profile: "test", At: now, Value: agent.Allowance{Allowed: &allowed}}, true},
		{"empty-provider", QuotaSnapshot{Provider: "", Profile: "test", At: now, Value: base.Value}, false},
		{"empty-profile", QuotaSnapshot{Provider: "agy", Profile: "", At: now, Value: base.Value}, false},
		{"nul-in-provider", QuotaSnapshot{Provider: "a\x00b", Profile: "test", At: now, Value: base.Value}, false},
		{"nul-in-profile", QuotaSnapshot{Provider: "agy", Profile: "t\x00st", At: now, Value: base.Value}, false},
		{"zero-time", QuotaSnapshot{Provider: "agy", Profile: "test", Value: base.Value}, false},
		{"unmeasured", QuotaSnapshot{Provider: "agy", Profile: "test", At: now}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.snap.Valid(); got != tc.want {
				t.Fatalf("Valid() = %v, want %v (%+v)", got, tc.want, tc.snap)
			}
		})
	}

	for _, tc := range []struct {
		pause QuotaPause
		want  string
	}{
		{QuotaPause{}, "agy\x00test"},
		{QuotaPause{Kind: agent.UsageLimit, Until: now}, "agy\x00test\x00stop\x00usage_limit"},
		{QuotaPause{Kind: agent.RateLimit, Until: now, Inferred: true, Model: "m1"}, "agy\x00test\x00model\x00m1"},
	} {
		snap := QuotaSnapshot{Provider: "agy", Profile: "test", At: now, Pause: tc.pause}
		if got := snap.StorageKey(); got != tc.want {
			t.Fatalf("StorageKey() = %q, want %q", got, tc.want)
		}
	}
}

func TestTurnUserTextAndWithoutVerbatim(t *testing.T) {
	turn := Turn{Prompt: "fix the build", ShellContext: "\n$ go test", Reply: agent.Result{Text: "done"}}
	turn.Reply.Activity.Scripts = map[int]string{1: "go test ./..."}
	turn.Reply.Activity.Clipped = true
	if got := turn.UserText(); got != "fix the build\n$ go test" {
		t.Fatalf("UserText() = %q", got)
	}
	clean := turn.WithoutVerbatim()
	if clean.Prompt != "fix the build" || clean.ShellContext != "" || clean.Reply.Text != "done" || clean.Reply.Activity.Scripts != nil || clean.Reply.Activity.Clipped {
		t.Fatalf("WithoutVerbatim() = %+v", clean)
	}
}
