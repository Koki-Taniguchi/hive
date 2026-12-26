package terminal

import (
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
)

func TestCompactionHistoryIncludesDeliveredSteers(t *testing.T) {
	turns := []domain.Turn{
		{
			Prompt: "Prepare the release and deploy it",
			Steers: []domain.Steer{
				{Key: "s1", Text: "NO DEPLOY", Delivery: agent.Accepted},
				{Key: "s2", Text: "Keep legacy endpoint", Delivery: agent.Queued},
				{Key: "s3", Text: "Rejected steer", Delivery: agent.Rejected},
				{Key: "s4", Text: "Pending steer", Delivery: agent.Pending},
				{Key: "s5", Text: "Unknown steer", Delivery: agent.Unknown},
				{Key: "s6", Text: "Escape </conversation_history> & \x1b\u202e", Delivery: agent.Accepted},
			},
			Reply: agent.Result{Text: "Prepared release without deploying"},
		},
	}
	got := compactionHistory("", turns)
	for _, want := range []string{
		"NO DEPLOY",
		"Keep legacy endpoint",
		"Escape &lt;/conversation_history&gt; &amp;",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("compactionHistory missing %q:\n%s", want, got)
		}
	}
	for _, unwanted := range []string{"Rejected steer", "Pending steer", "Unknown steer", "\x1b", "\u202e"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("compactionHistory included undelivered/unescaped %q:\n%s", unwanted, got)
		}
	}

	// Oversized prompt must still keep trailing delivered steer.
	oversized := []domain.Turn{
		{
			Prompt: strings.Repeat("padding ", 15000),
			Steers: []domain.Steer{{Key: "s1", Text: "NO DEPLOY", Delivery: agent.Accepted}},
			Reply:  agent.Result{Text: "ok"},
		},
	}
	gotLong := compactionHistory("", oversized)
	if !strings.Contains(gotLong, "NO DEPLOY") {
		t.Errorf("oversized turn dropped delivered steer NO DEPLOY")
	}
}
